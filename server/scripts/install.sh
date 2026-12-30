#!/bin/sh
# Build and install the sightline hub for the current user, with a systemd
# user service.  Run from the repository:  ./server/scripts/install.sh
# Needs Go 1.24+. adb (Android platform-tools) is needed for USB phones.
set -eu
prefix="${SIGHTLINE_PREFIX:-$HOME/.local}"
confdir="${XDG_CONFIG_HOME:-$HOME/.config}/sightline"
unitdir="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"
root="$(cd "$(dirname "$0")/.." && pwd)"

command -v go >/dev/null 2>&1 || { echo "Install Go 1.24 or newer first (https://go.dev/dl/)" >&2; exit 1; }
command -v adb >/dev/null 2>&1 || echo "Note: adb is not installed; USB phones need it (Arch: android-tools, Debian/Ubuntu: adb)."

version="$(git -C "$root" describe --tags --always --dirty 2>/dev/null || echo dev)"
(cd "$root" && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$version" -o "$root/sightline.bin" ./cmd/sightline)
install -d "$prefix/bin"
install -m 0755 "$root/sightline.bin" "$prefix/bin/sightline"
rm -f "$root/sightline.bin"
echo "Installed $prefix/bin/sightline ($version)"

install -d -m 0700 "$confdir"
[ -f "$confdir/config.yaml" ] || "$prefix/bin/sightline" init -config "$confdir/config.yaml" || true

if command -v systemctl >/dev/null 2>&1; then
  install -d "$unitdir"
  install -m 0644 "$root/packaging/systemd/sightline.service" "$unitdir/"
  systemctl --user daemon-reload
  systemctl --user try-restart sightline # an update only counts once the new version runs
  echo "Start it:            systemctl --user enable --now sightline"
  echo "Run while logged out: sudo loginctl enable-linger $USER"
fi
# An existing settings file is kept, so its port may not be the default one.
port="$(sed -n 's/^ *http: *"\{0,1\}[^"#]*:\([0-9][0-9]*\).*/\1/p' "$confdir/config.yaml" | head -n 1)"
echo "Then open http://localhost:${port:-7702} on this computer. The PIN is shown by: sightline pin"
echo "Page does not open?  journalctl --user -u sightline -n 20"
