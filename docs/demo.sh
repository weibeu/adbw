#!/usr/bin/env bash
# Redraws docs/pair.svg, the pairing screen, with a fake adb and dns-sd. Never
# touches your phones. Needs tmux.
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
STUB_DIR=$(mktemp -d)
export STUB_DIR
trap 'tmux -L adbw-demo kill-server 2>/dev/null; rm -rf "$STUB_DIR"' EXIT
(cd "$root" && go build -o "$STUB_DIR/adbw" ./cmd/adbw)
touch "$STUB_DIR"/{ads,conn,phones}
tmux -L adbw-demo new-session -d -x 98 -y 24 env STUB_DIR="$STUB_DIR" ADBW_STATE_DIR="$STUB_DIR/state" \
	ADBW_ADB="$root/tests/stub-adb" ADBW_DNSSD="$root/tests/stub-dns-sd" ADBW_LSOF="$root/tests/stub-lsof" "$STUB_DIR/adbw"
sleep 4
{ printf '\033[2m$\033[0m adbw\n'; tmux -L adbw-demo capture-pane -e -p; } | python3 "$root/docs/term2svg.py" >"$STUB_DIR/pair.svg"
mv "$STUB_DIR/pair.svg" "$root/docs/pair.svg"
echo "wrote docs/pair.svg"
