#!/usr/bin/env bash
# Runs the app's protocol client against the real hub (no iPhone needed): USB
# through a fake usbmuxd, Wi-Fi, a pulled cable during a file upload, and the
# way back. Needs Go and Xcode.
set -euo pipefail
cd "$(dirname "$0")/.."
WORK=$(mktemp -d /tmp/sightline.XXXX) # short: a socket's path has a limit
(cd ../server && go build -o "$WORK/" ./cmd/sightline ./tools/fakeusbmuxd)
swift build --build-tests 2>&1 | tail -1
cat > "$WORK/cfg.yaml" <<CFG
device:
  mode: off
server:
  http: "127.0.0.1:31080"
  rtsp: ""
  app: "127.0.0.1:31701"
  pin: "off"
  data_dir: $WORK/data
CFG
"$WORK/fakeusbmuxd" -socket "$WORK/mux" -app 127.0.0.1:31711 & MUX=$!
USBMUXD_SOCKET_ADDRESS="UNIX:$WORK/mux" "$WORK/sightline" run -config "$WORK/cfg.yaml" >"$WORK/hub.log" 2>&1 & HUB=$!
trap 'kill $HUB $MUX 2>/dev/null; cat "$WORK/hub.log"; rm -rf "$WORK"' EXIT
SIGHTLINE_INTEROP_RECORDINGS="$WORK/data/recordings" swift test --skip-build --filter HubInteropTests
