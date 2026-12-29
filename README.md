# adbw

Connects Android phones to adb over Wi-Fi. No IP addresses, ports or cables.

<img src="docs/pair.svg" alt="adbw showing a QR code to pair a phone" width="720">

## Install

macOS, and a phone with Android 11 or later.

```sh
curl -fsSL https://raw.githubusercontent.com/weibeu/adbw/master/install.sh | sh
```

Run it again to upgrade. If you don't have adb, adbw offers to install it with
Homebrew.

## Use

```sh
adbw                       # connect your phones; shows a QR code if there are none
adbw auto on               # connect by itself from now on
adbw install app.apk       # any adb command; connects first if needed
adbw -p pixel shell        # with several phones: part of a name, model or serial
```

You scan the code once per phone. After that, turning on Wireless debugging is
enough. For a one-tap switch, add its tile to Quick Settings: Developer
options → Quick settings developer tiles.

Plain `adb` works too once a phone is connected.

## Commands

```
adbw [-p <phone>]            connect
adbw [-p <phone>] <adb …>    run an adb command on a phone
adbw pair [<code>]           pair another phone, by QR or 6-digit code
adbw ls [--json]             your phones and whether they are connected
adbw use <phone> | --none    phone to use when several are connected
adbw disconnect [<phone>]    disconnect one or all
adbw forget <phone>          take a phone off the list
adbw auto [on|off]           connect by itself, starting at login
```

## If it doesn't connect

- **The phone isn't found.** It must be on the same network as the Mac. Guest
  and office Wi-Fi often keep devices apart.
- **"macOS is blocking local network access".** Allow your terminal in System
  Settings → Privacy & Security → Local Network, then run `adb kill-server`.
- **It worked yesterday.** Android turns Wireless debugging off when the phone
  restarts or leaves the Wi-Fi. Turn it on again.

## How it works

- Phones announce themselves over mDNS, so changed addresses and ports don't
  matter.
- It connects over IPv6 first. Some phones stop answering on IPv4 while IPv6
  keeps working, which makes `adb connect` hang or fail.
- It runs the adb server with adb's own Wi-Fi auto-connect off, which would
  list phones twice. An adb server started by another app is replaced, unless
  a device is using it.
- After pairing, it offers to stop Android from forgetting your Mac after 7
  days without use (`adb_allowed_connection_time`).
- Known phones are listed in `~/.local/state/adbw`. Nothing leaves your
  network.

## Development

Go, with [Cobra](https://github.com/spf13/cobra) and Charm's
[Bubble Tea](https://github.com/charmbracelet/bubbletea),
[Fang](https://github.com/charmbracelet/fang),
[Huh](https://github.com/charmbracelet/huh) and
[Lip Gloss](https://github.com/charmbracelet/lipgloss).

```sh
go install ./cmd/adbw
go test ./...     # unit tests
tests/run.sh      # end-to-end, with a fake adb and mDNS
docs/demo.sh      # redraws the picture above
```

## Uninstall

```sh
adbw auto off
rm "$(command -v adbw)" && rm -rf ~/.local/state/adbw
```

MIT license.
