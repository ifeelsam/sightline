#!/bin/sh
# Installs or updates the Sightline hub for the current user and starts it:
#   curl -fsSL https://raw.githubusercontent.com/ifeelsam/sightline/main/server/scripts/install.sh | sh
# On a Mac, the app with the hub inside it instead:
#   curl -fsSL https://raw.githubusercontent.com/ifeelsam/sightline/main/server/scripts/install.sh | sh -s -- --mac-app
# In a copy of the repository it builds that copy instead. Settings and
# recordings are kept. Needs curl and tar; Go is only borrowed if it is missing.
# SIGHTLINE_PREFIX (default ~/.local) and SIGHTLINE_REF (default main) change
# where it goes and which version it is.
set -eu

fail() { echo "sightline: $*" >&2; exit 1; }

go_is_new_enough() {
  command -v go >/dev/null 2>&1 || return 1
  minor="$(go env GOVERSION 2>/dev/null | sed -n 's/^go1\.\([0-9]*\).*/\1/p')"
  [ "${minor:-0}" -ge 24 ]
}

# Downloads Go into the temporary folder, only for this build.
borrow_go() {
  case "$(uname -s)-$(uname -m)" in
    Linux-x86_64) file=linux-amd64 sum=1fc94b57134d51669c72173ad5d49fd62afb0f1db9bf3f798fd98ee423f8d730 ;;
    Linux-aarch64 | Linux-arm64) file=linux-arm64 sum=74d97be1cc3a474129590c67ebf748a96e72d9f3a2b6fef3ed3275de591d49b3 ;;
    Linux-armv6l | Linux-armv7l) file=linux-armv6l sum=a26b1e54c0fe7b0babc79716a89b830f1cde54f6c6f914a9995d3f0d0bdd0242 ;;
    Darwin-arm64) file=darwin-arm64 sum=f282d882c3353485e2fc6c634606d85caf36e855167d59b996dbeae19fa7629a ;;
    Darwin-x86_64) file=darwin-amd64 sum=6cc6549b06725220b342b740497ffd24e0ebdcef75781a77931ca199f46ad781 ;;
    *) fail "no ready-made Go for this computer. Install Go 1.24 or newer (https://go.dev/dl/) and run this again." ;;
  esac
  echo "Downloading Go to build with (about 80 MB, removed afterwards)..."
  curl -fsSL -o "$tmp/go.tar.gz" "https://go.dev/dl/go1.24.13.$file.tar.gz"
  got="$( (sha256sum "$tmp/go.tar.gz" 2>/dev/null || shasum -a 256 "$tmp/go.tar.gz") | cut -d ' ' -f 1)"
  [ "$got" = "$sum" ] || fail "the Go download is damaged (wrong checksum). Try again."
  tar -xzf "$tmp/go.tar.gz" -C "$tmp"
  PATH="$tmp/go/bin:$PATH"
  export GOCACHE="$tmp/cache"
}

# Everything is in a function, so a download cut short runs nothing.
main() {
  [ "$(id -u)" != 0 ] || [ -z "${SUDO_USER:-}" ] || fail "run this without sudo: it installs for your own user."
  case "${1:-}" in
    "") ;;
    --mac-app)
      [ "$(uname -s)" = Darwin ] || fail "the Mac app needs a Mac. Without --mac-app this installs the hub."
      xcode-select -p >/dev/null 2>&1 || fail "building the app needs Apple's command line tools. Run: xcode-select --install   and then this again." ;;
    *) fail "unknown option $1" ;;
  esac
  prefix="${SIGHTLINE_PREFIX:-$HOME/.local}"
  conf="${XDG_CONFIG_HOME:-$HOME/.config}"
  tmp="$(mktemp -d)"
  trap 'rm -rf "$tmp"' EXIT
  trap 'exit 1' INT TERM

  root="$(cd "$(dirname "$0")/.." 2>/dev/null && pwd)" || root=
  if [ -f "$root/cmd/sightline/main.go" ]; then
    version="$(git -C "$root" describe --tags --always --dirty 2>/dev/null || echo dev)"
  else
    ref="${SIGHTLINE_REF:-main}"
    echo "Downloading Sightline ($ref)..."
    curl -fsSL -o "$tmp/src.tar.gz" "https://github.com/ifeelsam/sightline/archive/$ref.tar.gz"
    mkdir "$tmp/src"
    tar -xzf "$tmp/src.tar.gz" -C "$tmp/src" --strip-components 1
    root="$tmp/src/server"
    version="$ref-$(date +%Y%m%d)"
  fi
  go_is_new_enough || borrow_go
  if [ "${1:-}" = --mac-app ]; then
    INSTALL=1 bash "$root/../mac/scripts/build.sh"
    echo "Open Sightline from Applications: it lives in the menu bar. Was it running? Quit it there first."
    return
  fi

  echo "Building..."
  (cd "$root" && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$version" -o "$tmp/sightline" ./cmd/sightline)
  install -d "$prefix/bin"
  install -m 0755 "$tmp/sightline" "$prefix/bin/sightline"
  echo "Installed $prefix/bin/sightline ($version)"

  install -d -m 0700 "$conf/sightline"
  [ -f "$conf/sightline/config.yaml" ] || "$prefix/bin/sightline" init -config "$conf/sightline/config.yaml" >/dev/null
  # An existing settings file is kept, so its port may not be the default one.
  port="$(sed -n "s/^ *http: *[\"']\{0,1\}[^\"'#]*:\([0-9][0-9]*\).*/\1/p" "$conf/sightline/config.yaml" | head -n 1)"
  page="http://localhost:${port:-7702}"

  command -v adb >/dev/null 2>&1 || echo "Note: phones with USB debugging on need adb (Debian/Ubuntu: sudo apt install adb, Arch: android-tools, macOS: brew install android-platform-tools)."
  case ":$PATH:" in
    *":$prefix/bin:"*) cmd=sightline ;;
    *) cmd="$prefix/bin/sightline" ;;
  esac

  if ! command -v systemctl >/dev/null 2>&1; then
    echo "Start it with:  $cmd run"
    echo "Then open $page. The PIN is shown by:  $cmd pin"
    return
  fi
  install -d "$conf/systemd/user"
  sed "s|%h/.local/bin/sightline|$prefix/bin/sightline|" "$root/packaging/systemd/sightline.service" > "$conf/systemd/user/sightline.service"
  if ! { systemctl --user daemon-reload && systemctl --user enable sightline && systemctl --user restart sightline; }; then
    fail "installed, but the service could not be started. Log in to this computer directly (not with su or sudo) and run: systemctl --user enable --now sightline"
  fi
  n=0
  until curl -fs -o /dev/null "$page/api/info"; do
    n=$((n + 1))
    if [ "$n" -ge 10 ]; then
      journalctl --user -u sightline -n 5 --no-pager -o cat >&2 || true
      fail "installed, but $page does not answer. The lines above say why."
    fi
    sleep 1
  done
  echo
  echo "Sightline is running."
  echo "  On this computer:   $page"
  echo "  From other devices: use this computer's address instead of localhost"
  echo "  PIN for controls:   $("$prefix/bin/sightline" pin)"
  [ -f /etc/udev/rules.d/70-sightline.rules ] || echo "To allow phones on a USB cable:  $cmd usb-rule | sudo sh"
  echo "To keep it running while you are logged out:  sudo loginctl enable-linger $(id -un)"
  echo "Guide: https://github.com/ifeelsam/sightline/blob/main/docs/GUIDE.md"
}

main "$@"
