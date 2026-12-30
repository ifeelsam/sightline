#!/usr/bin/env bash
# Runs the app's protocol client against the real hub (no phone needed): both
# paths, a pulled cable during a file upload, and the way back. Needs Go and a JDK.
set -euo pipefail
cd "$(dirname "$0")/.."
WORK=$(mktemp -d)
(cd ../server && go build -o "$WORK/sightline" ./cmd/sightline)
cat > "$WORK/cfg.yaml" <<CFG
device:
  mode: off
server:
  http: "127.0.0.1:30080"
  rtsp: ""
  app: "127.0.0.1:30701"
  pin: "off"
  data_dir: $WORK/data
CFG
"$WORK/sightline" run -config "$WORK/cfg.yaml" >"$WORK/hub.log" 2>&1 & HUB=$!
trap 'kill $HUB 2>/dev/null; cat "$WORK/hub.log"' EXIT
SIGHTLINE_INTEROP_RECORDINGS="$WORK/data/recordings" ./gradlew testDebugUnitTest --tests '*HubInteropTest' --rerun
