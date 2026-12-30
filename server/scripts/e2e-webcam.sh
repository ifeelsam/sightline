#!/usr/bin/env bash
# Tests `sightline webcam` with a real virtual webcam: Linux with v4l2loopback
# loaded (video_nr=10, exclusive_caps=1), Go and ffmpeg. Runs in CI.
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/.." && pwd)
WORK=$(mktemp -d)
PIDS=()
cleanup() { for p in "${PIDS[@]}"; do kill "$p" 2>/dev/null || true; done; wait 2>/dev/null || true; }
trap cleanup EXIT
cd "$ROOT"
go build -o "$WORK/" ./cmd/sightline ./tools/fakecam
cd "$WORK"
ffmpeg -loglevel error -f lavfi -i testsrc2=size=1280x720:rate=30 -t 10 -c:v libx264 -preset veryfast -g 30 -bf 0 -pix_fmt yuv420p -f h264 v.h264
cat > cfg.yaml <<CFG
device:
  mode: off
server:
  http: "127.0.0.1:28080"
  rtsp: ":28554"
  app: "127.0.0.1:27701"
  data_dir: $WORK/data
CFG
# look: what an app sees in 2 seconds: how many pictures, and how many differ.
look() {
  timeout 20 ffmpeg -loglevel error -y -f v4l2 -i /dev/video10 -t 2 -f framemd5 seen.txt || true
  grep -v '^#' seen.txt | awk '{print $NF}' > sums; echo "$(wc -l < sums) $(sort -u sums | wc -l)"
}
expect() { # what, test on $n (pictures) and $d (different ones)
  read -r n d < <(look)
  if eval "$2"; then echo "PASS $1 ($n pictures, $d different)"; else echo "FAIL $1 ($n pictures, $d different)"; cat webcam.log; exit 1; fi
}
./sightline run -config cfg.yaml >hub.log 2>&1 & PIDS+=($!)
./sightline webcam -config cfg.yaml >webcam.log 2>&1 & PIDS+=($!)
sleep 2
expect "a webcam before any camera is there" '[ $n -gt 5 ] && [ $d -eq 1 ]'
./fakecam -video v.h264 -usb 127.0.0.1:27701 >cam.log 2>&1 & CAM=$!; PIDS+=($CAM)
sleep 5
expect "the camera's video" '[ $d -gt 40 ]'
kill $CAM; sleep 2
expect "still there while the camera is away" '[ $n -gt 5 ] && [ $d -eq 1 ]'
./fakecam -video v.h264 -usb 127.0.0.1:27701 >cam.log 2>&1 & PIDS+=($!)
sleep 8
expect "video again when it is back" '[ $d -gt 40 ]'
