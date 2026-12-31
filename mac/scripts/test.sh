#!/usr/bin/env bash
# The app's tests against the real hub, with two fake phones (H.264 and H.265).
# Needs Xcode, Go and ffmpeg. The app itself runs with LOOK=folder.
set -euo pipefail
cd "$(dirname "$0")/.."
WORK=$(mktemp -d)
PIDS=()
trap 'kill "${PIDS[@]}" 2>/dev/null; wait 2>/dev/null; rm -rf "$WORK"' EXIT
(cd ../server && go build -o "$WORK/" ./cmd/sightline ./tools/fakecam) & BUILD=$!
swift build --build-tests >"$WORK/build.log" 2>&1 || { grep -E "error" "$WORK/build.log"; exit 1; }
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
  pin: "${PIN:-4321}"
  data_dir: $WORK/data
CFG
"$WORK/sightline" run -config "$WORK/cfg.yaml" >"$WORK/hub.log" 2>&1 & PIDS+=($!)
for c in h264 h265; do
  "$WORK/fakecam" -video "$WORK/v.$c" -audio "$WORK/a.aac" -codec $c -id cam-$c -name cam-$c -usb 127.0.0.1:37701 >"$WORK/$c.log" 2>&1 & PIDS+=($!)
done
# LOOK=folder saves pictures of the app instead. Muted, because the fake phones send a tone.
# PIN=off unlocks the controls, ARGS="-open /recordings" shows the recordings.
if [ -n "${LOOK:-}" ]; then
  mkdir -p "$LOOK"; rm -f "$LOOK"/window*.png "$LOOK/video.png"
  api() { curl -s -b "$WORK/jar" -c "$WORK/jar" "http://127.0.0.1:37080/api/$1" "${@:2}"; }
  until [ "$(api cameras | grep -o cam-h26 | wc -l)" -ge 2 ]; do sleep 0.2; done
  api login -d '{"pin":"4321"}' >/dev/null; cam=$(api cameras | python3 -c 'import json,sys; print(json.load(sys.stdin)[0]["id"])')
  api "cameras/$cam/record" -d '{"action":"start"}' >/dev/null; sleep 3; api "cameras/$cam/record" -d '{"action":"stop"}' >/dev/null
  "$(swift build --show-bin-path)/Sightline" -hub 127.0.0.1:37080 -muted YES -look "$LOOK" ${ARGS:-} & PIDS+=($!)
  for _ in $(seq 60); do compgen -G "$LOOK/window*.png" >/dev/null && break; sleep 0.5; done
  sleep 1; exit
fi
SIGHTLINE_BIN="$WORK/sightline" SIGHTLINE_HUB=127.0.0.1:37080 swift test --skip-build >"$WORK/test.log" 2>&1 && ok=1 || ok=0
grep -E "error|failed|passed \(|Executed" "$WORK/test.log" || true
[ $ok = 1 ] || { tail -20 "$WORK/hub.log"; exit 1; }
