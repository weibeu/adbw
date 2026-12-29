#!/usr/bin/env bash
# End-to-end tests for adbw: builds the binary, then drives it against a fake
# adb, dns-sd and launchctl in a throwaway directory. Never touches your adb
# server, phones or LaunchAgents.
set -o nounset -o pipefail

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/.." && pwd)

STUB_DIR=$(mktemp -d)
listener=
trap '[[ -n $listener ]] && kill "$listener"; rm -rf -- "$STUB_DIR"' EXIT
ADBW=$STUB_DIR/adbw
(cd "$root" && go build -o "$ADBW" ./cmd/adbw) || exit 1

export STUB_DIR NO_COLOR=1 ADBW_TEST_LOOPBACK=1
export ADBW_ADB=$here/stub-adb ADBW_DNSSD=$here/stub-dns-sd ADBW_LSOF=$here/stub-lsof
export ADBW_LAUNCHCTL=$here/stub-launchctl ADBW_AGENTS_DIR=$STUB_DIR/agents ADBW_STATE_DIR=$STUB_DIR/state
unset ADB_SERVER_SOCKET ANDROID_ADB_SERVER_PORT ANDROID_ADB_SERVER_ADDRESS

# Ports that accept connections, standing in for the phones'.
python3 -c '
import socket, select, sys
ss = [socket.create_server(("127.0.0.1", 0)) for _ in range(3)]
print(*[s.getsockname()[1] for s in ss], flush=True)
while True:
    for s in select.select(ss, [], [])[0]: s.accept()[0].close()
' >"$STUB_DIR/ports" &
listener=$!
until [[ -s $STUB_DIR/ports ]]; do sleep 0.05; done
read -r P1 P2 PAIR <"$STUB_DIR/ports"

pass=0 fail=0
ok() { pass=$((pass + 1)); printf '  ok   %s\n' "$1"; }
no() { fail=$((fail + 1)); printf '  FAIL %s\n' "$1"; [[ -z ${out:-} ]] || LC_ALL=C tr -cd '\n -~' <<<"$out" | tail -12 | cut -c1-200 | sed 's/^/       | /'; }
check() { # name, command…: passes when the command succeeds
	local n=$1
	shift
	if "$@" >/dev/null 2>&1; then ok "$n"; else no "$n"; fi
}
says() { grep -qF -- "$1" <<<"$out"; }
called() { grep -qF -- "$1" "$STUB_DIR/calls"; }
not() { ! "$@"; }
conns() { grep -c . "$STUB_DIR/conn"; }
run() { out=$("$ADBW" "$@" </dev/null 2>&1); rc=$?; }

helpers() { ps -Ao args | grep -c "^bash $here/stub-dns-sd ${1:-}"; } # how many run now

# A fresh world: two phones, "Ana's S25" paired and "Ben's Pixel" not.
reset() {
	rm -rf "$STUB_DIR"/{state,agents,server,broken-server,blocked,secret,pairs-as,timeout}
	: >"$STUB_DIR/calls"; : >"$STUB_DIR/conn"; : >"$STUB_DIR/ads"
	printf '%s\n' "$P1|SER1|Ana's S25|SM-S938B|yes" "$P2|SER2|Ben's Pixel|Pixel 8|no" >"$STUB_DIR/phones"
}
advertise() { echo "adb-$1-abc123|_adb-tls-connect._tcp|$2" >>"$STUB_DIR/ads"; }
both_paired() { sed -i '' 's/|no$/|yes/' "$STUB_DIR/phones"; }

# Runs adbw in a terminal in the background; type into it with `keys`.
tty_start() {
	rm -f "$STUB_DIR"/{keys,screen,rc}
	mkfifo "$STUB_DIR/keys"
	python3 "$here/terminal.py" "$STUB_DIR" "$ADBW" "$@" &
	tty=$!
}
keys() { printf '%b' "$1" >"$STUB_DIR/keys" & } # in the background: blocks if adbw is gone
until_screen() { # text: wait up to 6 s for it to show
	for _ in $(seq 60); do grep -qF -- "$1" "$STUB_DIR/screen" 2>/dev/null && return
		[[ -f $STUB_DIR/rc ]] && break
		sleep 0.1
	done
	out=$(tail -c 1500 "$STUB_DIR/screen")
	return 1
}
tty_end() {
	for _ in $(seq 60); do [[ -f $STUB_DIR/rc ]] && break; sleep 0.1; done
	rc=$(cat "$STUB_DIR/rc" 2>/dev/null || { kill $tty; echo hung; })
	out=$(tail -c 1500 "$STUB_DIR/screen")
}

echo "connect"
reset; advertise SER1 "$P1"
run
check "connects a paired phone by name" says "Ana's S25 connected"
check "exits 0" test $rc = 0
check "its server has auto-connect off" not called auto
run
check "running again keeps one connection" test "$(conns)" = 1
echo "adb-SER1-abc123._adb-tls-connect._tcp" >>"$STUB_DIR/conn"
run
check "drops a duplicate connection" test "$(cat "$STUB_DIR/conn")" = "127.0.0.1:$P1"

reset; advertise SER2 "$P2"
run
check "an unpaired phone: says so and fails" says "not paired with this Mac"
check "exit code 1" test $rc = 1
advertise SER1 "$P1"
run
check "someone else's phone nearby doesn't matter" test $rc = 0

reset
run
check "no phones: says what to do" says "Turn on Wireless debugging"

reset; advertise SER1 "$P1"; run
: >"$STUB_DIR/ads"; : >"$STUB_DIR/conn"
run
check "a known phone connects without an advertisement" says "Ana's S25 connected"

reset; touch "$STUB_DIR/blocked"
run
check "blocked local network: points at the setting" says "Local Network"

echo "adb server"
reset; advertise SER1 "$P1"; echo 999991 >"$STUB_DIR/server"
run
check "an idle server from elsewhere is replaced" called kill-server
reset; advertise SER1 "$P1"; echo 999991 >"$STUB_DIR/server"; echo "USBPHONE" >"$STUB_DIR/conn"
run
check "one in use is left alone" not called kill-server
check "and used" says "Ana's S25 connected"
reset; advertise SER1 "$P1"; "$ADBW_ADB" start-server
mkdir -p "$STUB_DIR/state"; cp "$STUB_DIR/server" "$STUB_DIR/state/server-5037.pid"; touch "$STUB_DIR/broken-server"
run
check "one that can't reach the network is restarted" says "Ana's S25 connected"

echo "adb commands"
reset; both_paired; advertise SER1 "$P1"
run install "my app.apk"
check "connects first, then runs" says "ran on Ana's S25: install my app.apk"
run shell exit
check "passes the exit code on" test $rc = 7
advertise SER2 "$P2"; run
run logcat
check "two phones: asks which" says "choose with -p"
run -p pixel logcat -d
check "-p picks one" says "ran on Ben's Pixel: logcat -d"
run use s25; run logcat
check "use sets the default" says "ran on Ana's S25"
run -p pixel logcat
check "-p beats the default" says "ran on Ben's Pixel"
run use --none; run logcat
check "use --none clears it" test $rc = 1
run -p nokia shell
check "unknown name: lists yours" says "you have Ana's S25, Ben's Pixel"
run version
check "commands without a phone go straight through" says "plain: version"
run pair 10.0.0.2:4000 123456
check "adb's own pair still works" called "pair 10.0.0.2:4000 123456"

echo "phones"
run ls
check "ls shows both connected" test "$(grep -c 'connected · Wi-Fi' <<<"$out")" = 2
run disconnect pixel
check "disconnect one" test "$(conns)" = 1
run ls --json
check "json is valid" python3 -c 'import json,sys; r=json.loads(sys.argv[1]); assert [p["status"] for p in r]==["connected","nearby"], r' "$out"
run forget pixel; run ls
check "forget takes it off the list" not says "Ben's Pixel"
check "and it counts as unknown" says "1 phone nearby"

echo "pair"
reset; advertise SER2 "$P2"; echo "$P2" >"$STUB_DIR/pairs-as"; echo 123456 >"$STUB_DIR/secret"
echo "adb-SER2-abc123|_adb-tls-pairing._tcp|$PAIR" >>"$STUB_DIR/ads"
run pair 000000
check "wrong code" says "didn't match"
run pair 123456
check "right code pairs and connects" says "Ben's Pixel connected"
run pair 12
check "not a code" says "6 digits"

reset; advertise SER2 "$P2"; echo "$P2" >"$STUB_DIR/pairs-as"; echo any >"$STUB_DIR/secret"; echo 604800000 >"$STUB_DIR/timeout"
tty_start
check "screen: names the phone to pair" until_screen "Ben's Pixel is nearby but not paired"
check "screen: waits for a scan" test "$(helpers "-B _adb-tls-pairing")" -ge 1
echo "adb-SER2-abc123|_adb-tls-pairing._tcp|$PAIR" >>"$STUB_DIR/ads"
check "screen: offers to type a code when the phone shows one" until_screen "is showing a pairing code"
keys 123456
check "screen: asks to keep the pairing" until_screen "paired for good?"
keys '\r'
check "screen: offers automatic mode" until_screen "Connect by itself"
keys '\r'
tty_end
check "screen: ends well" test "$rc" = 0
check "timeout turned off on the phone" called "settings put global adb_allowed_connection_time 0"
check "automatic mode installed" test -f "$STUB_DIR/agents/io.github.weibeu.adbw.plist"

reset
tty_start
check "nothing around: shows the steps" until_screen "Waiting for a phone"
advertise SER1 "$P1"
tty_end
check "a known phone turning up ends the wait" test "$rc" = 0
check "and is connected" test "$(conns)" = 1
reset
tty_start; until_screen "Waiting for a phone"; keys '\x03'; tty_end
check "ctrl+c leaves with 130" test "$rc" = 130

reset
tty_start; until_screen "Waiting for a phone"; pkill -HUP -x -P "$tty" adbw; tty_end
sleep 0.2
check "closing the window leaves nothing running" test "$(helpers)" = 0

echo "auto"
reset; both_paired; advertise SER1 "$P1"; run
run auto on
check "on" called "launchctl bootstrap"
check "the plist is valid" plutil -lint "$STUB_DIR/agents/io.github.weibeu.adbw.plist"
"$ADBW_ADB" kill-server; : >"$STUB_DIR/ads"
sed -i '' "s/127.0.0.1:$P1/127.0.0.1:1/" "$STUB_DIR/state/phones.json" # it moved
"$ADBW" auto run 2>"$STUB_DIR/auto.log" & auto=$!
sleep 0.5
check "idle: doesn't start an adb server" not test -f "$STUB_DIR/server"
until_conns() { for _ in $(seq 40); do [[ $(conns) == "$1" ]] && return; sleep 0.1; done; return 1; }
advertise SER1 "$P1"; advertise SER2 "$P2"
check "connects a known phone when it turns up" until_conns 1
sleep 0.5
check "but never an unknown one" test "$(cat "$STUB_DIR/conn")" = "127.0.0.1:$P1"
run disconnect
: >"$STUB_DIR/ads"; sleep 0.3; advertise SER1 "$P1"; sleep 0.8
check "leaves a phone you disconnected alone" test "$(conns)" = 0
kill $auto; wait $auto
check "stops cleanly" test $? = 0
run auto off
check "off" not test -f "$STUB_DIR/agents/io.github.weibeu.adbw.plist"

echo
echo "$pass passed, $fail failed"
sleep 0.2
left=$(helpers)
[[ $left == 0 ]] || { echo "$left dns-sd processes left behind"; fail=1; }
[[ $fail == 0 ]]
