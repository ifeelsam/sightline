#!/bin/sh
# Build and install the phonecam hub for the current user, with a systemd
# user service.  Run from the repository:  ./server/scripts/install.sh
# Needs Go 1.24+. adb (Android platform-tools) is needed for USB phones.
set -eu
prefix="${PHONECAM_PREFIX:-$HOME/.local}"
confdir="${XDG_CONFIG_HOME:-$HOME/.config}/phonecam"
unitdir="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"
root="$(cd "$(dirname "$0")/.." && pwd)"

command -v go >/dev/null 2>&1 || { echo "Install Go 1.24 or newer first (https://go.dev/dl/)" >&2; exit 1; }
command -v adb >/dev/null 2>&1 || echo "Note: adb is not installed; USB phones need it (Arch: android-tools, Debian/Ubuntu: adb)."

version="$(git -C "$root" describe --tags --always --dirty 2>/dev/null || echo dev)"
(cd "$root" && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$version" -o "$root/phonecam.bin" ./cmd/phonecam)
install -d "$prefix/bin"
install -m 0755 "$root/phonecam.bin" "$prefix/bin/phonecam"
rm -f "$root/phonecam.bin"
echo "Installed $prefix/bin/phonecam ($version)"

install -d -m 0700 "$confdir"
[ -f "$confdir/config.yaml" ] || "$prefix/bin/phonecam" init -config "$confdir/config.yaml" || true

if command -v systemctl >/dev/null 2>&1; then
  install -d "$unitdir"
  install -m 0644 "$root/packaging/systemd/phonecam.service" "$unitdir/"
  systemctl --user daemon-reload
  echo "Start it:            systemctl --user enable --now phonecam"
  echo "Run while logged out: sudo loginctl enable-linger $USER"
fi
echo "Then open http://localhost:8080 . The PIN is shown by: phonecam pin"
