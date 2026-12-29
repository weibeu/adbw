#!/bin/sh
# Installs or upgrades adbw from the latest release:
#   curl -fsSL https://raw.githubusercontent.com/weibeu/adbw/master/install.sh | sh
# Set ADBW_INSTALL_DIR to choose where. Never uses sudo.
set -eu

base=${ADBW_RELEASE_URL:-https://github.com/weibeu/adbw/releases/latest/download}

say() { printf '› %s\n' "$*" >&2; }
die() { printf '✗ %s\n' "$*" >&2; exit 1; }

[ "$(uname -s)" = Darwin ] || die "adbw runs on macOS"
case $(uname -m) in
arm64) file=adbw-darwin-arm64 ;;
x86_64) file=adbw-darwin-amd64 ;;
*) die "no build for $(uname -m)" ;;
esac

on_path() { case ":$PATH:" in *":$1:"*) return 0 ;; esac; return 1; }

# An existing install, else the first of these on PATH that we may write to.
dir=${ADBW_INSTALL_DIR:-}
if [ -z "$dir" ] && old=$(command -v adbw); then dir=$(dirname "$old"); fi
if [ -z "$dir" ]; then
	for d in "$HOME/.local/bin" /opt/homebrew/bin /usr/local/bin; do
		if on_path "$d" && [ -d "$d" ] && [ -w "$d" ]; then dir=$d; break; fi
	done
fi
dir=${dir:-$HOME/.local/bin}
dest=$dir/adbw
if [ -e "$dest" ] && ! "$dest" --version 2>/dev/null | grep -q '^adbw version'; then
	die "$dest exists and is something else; not replacing it"
fi

mkdir -p "$dir"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
say "downloading $file"
curl -fsSL "$base/$file" -o "$tmp/$file" || die "download failed"
curl -fsSL "$base/checksums.txt" -o "$tmp/checksums.txt" || die "download failed"
(cd "$tmp" && grep " $file\$" checksums.txt | shasum -a 256 -c - >/dev/null 2>&1) || die "checksum doesn't match"
chmod 755 "$tmp/$file"
cp "$tmp/$file" "$dir/.adbw.new"
mv -f "$dir/.adbw.new" "$dest"
say "installed $("$dest" --version) to $dest"

# The automatic mode keeps running the old version until it restarts.
if [ "$("$dest" auto)" = on ]; then "$dest" auto on; fi

if on_path "$dir"; then
	say "connect a phone: adbw"
else
	say "add it to your PATH, then open a new terminal and run adbw:"
	printf "  echo 'export PATH=\"%s:\$PATH\"' >> ~/.zshrc\n" "$dir" >&2
fi
