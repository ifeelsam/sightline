#!/usr/bin/env bash
# The app's tests against the real hub, with two fake phones (H.264 and H.265).
# Needs Xcode, Go and ffmpeg. The app itself runs with LOOK=folder.
set -euo pipefail
cd "$(dirname "$0")/.."
WORK=$(mktemp -d)
PIDS=()
trap 'kill "${PIDS[@]}" 2>/dev/null; rm -rf "$WORK"' EXIT
(cd ../server && go build -o "$WORK/" ./cmd/sightline ./tools/fakecam) & BUILD=$!
swift build --build-tests 2>&1 | grep -E "error|warning: [^u]" || true
wait $BUILD
make() { ffmpeg -v error -y -f lavfi -i testsrc2=size=1280x720:rate=30 -t 10 -g 30 -bf 0 -pix_fmt yuv420p "$@"; }
make -c:v libx264 -preset veryfast -f h264 "$WORK/v.h264"
make -c:v libx265 -preset ultrafast -x265-params log-level=error:keyint=30:bframes=0 -f hevc "$WORK/v.h265"
ffmpeg -v error -y -f lavfi -i sine=frequency=440:sample_rate=48000 -t 10 -c:a aac -ac 1 -f adts "$WORK/a.aac"
cat > "$WORK/cfg.yaml" <<CFG
device:
  mode: off
server:
  name: Testhub
  usb: false
  http: "127.0.0.1:37080"
  rtsp: ""
  app: "127.0.0.1:37701"
  pin: "4321"
  data_dir: $WORK/data
CFG
"$WORK/sightline" run -config "$WORK/cfg.yaml" >"$WORK/hub.log" 2>&1 & PIDS+=($!)
for c in h264 h265; do
  "$WORK/fakecam" -video "$WORK/v.$c" -audio "$WORK/a.aac" -codec $c -id cam-$c -name cam-$c -usb 127.0.0.1:37701 >"$WORK/$c.log" 2>&1 & PIDS+=($!)
done
# LOOK=folder saves pictures of the app instead. Muted, because the fake phones send a tone.
if [ -n "${LOOK:-}" ]; then
  "$(swift build --show-bin-path)/Sightline" -hub 127.0.0.1:37080 -muted YES -look "$LOOK" ${ARGS:-} & PIDS+=($!)
  sleep 9; exit
fi
SIGHTLINE_HUB=127.0.0.1:37080 swift test --skip-build 2>&1 | grep -E "error|failed|passed|Executed" || true
[ "${PIPESTATUS[0]}" = 0 ] || { tail -20 "$WORK/hub.log"; exit 1; }
