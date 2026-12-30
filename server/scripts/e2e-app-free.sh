#!/usr/bin/env bash
# End-to-end test of app-free mode (scrcpy over ADB) without a phone: fake-adb
# lists one phone on USB and Wi-Fi, and two fakephones serve its video.
# Covers unplugging, plugging back in, giving way to the Sightline app, changing
# settings and shutting down. Needs Go, ffmpeg, ffprobe, curl and python3.
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/.." && pwd)
WORK=$(mktemp -d)
PIDS=()
cleanup() { for p in "${PIDS[@]}"; do kill "$p" 2>/dev/null || true; done; wait 2>/dev/null || true; }
trap cleanup EXIT
cd "$ROOT"
go build -o "$WORK/" ./cmd/sightline ./tools/fakecam ./tools/fakephone
cd "$WORK"
ffmpeg -hide_banner -loglevel error -y -f lavfi -i testsrc2=size=1280x720:rate=30 -t 5 -c:v libx264 -preset veryfast -g 30 -bf 0 -pix_fmt yuv420p -f h264 v.h264
cat > cfg.yaml <<CFG
device:
  mode: auto
camera:
  size: 1280x720
server:
  http: "127.0.0.1:29080"
  rtsp: "127.0.0.1:29554"
  app: "127.0.0.1:29701"
  pin: "off"
  data_dir: $WORK/data
relay:
  min_backoff: 200ms
  max_backoff: 1s
  failback_check: 500ms
adb:
  binary: $ROOT/scripts/fake-adb
CFG

export FAKE_ADB_STATE="$WORK/adb"
mkdir adb
echo 29183 > adb/port_usb
echo 29184 > adb/port_wifi
USB="R58TEST device usb:1-1 model:Fake_Phone"
WIFI="192.0.2.7:5555 device model:Fake_Phone"
devices() { printf '%s\n' "$@" > adb/devices.new; mv adb/devices.new adb/devices; }
unplug() { kill "$1"; wait "$1" 2>/dev/null || true; }
usb_cable() { ./fakephone -in v.h264 -width 1280 -height 720 -listen 127.0.0.1:29183 >>phone.log 2>&1 & CABLE=$!; PIDS+=("$CABLE"); }
devices "$USB" "$WIFI"
usb_cable
./fakephone -in v.h264 -width 1280 -height 720 -listen 127.0.0.1:29184 >>phone.log 2>&1 & PIDS+=($!)

API=http://127.0.0.1:29080
pass=true
check() { if eval "$2"; then echo "PASS $1"; else echo "FAIL $1"; pass=false; fi; }
# cams EXPR: true when the Python expression holds; u = app-free camera, a = the app's (or None).
cams() {
  curl -s $API/api/cameras | python3 -c "
import json,sys
c=json.load(sys.stdin); u=next(x for x in c if x['id']=='usb'); a=next((x for x in c if x['id']!='usb'),None)
sys.exit(not ($1))" 2>/dev/null
}
soon() { for _ in $(seq 75); do if cams "$1"; then return 0; fi; sleep 0.2; done; return 1; }
clean_video() {
  rm -f out.mkv
  timeout 15 ffmpeg -hide_banner -loglevel error -y -rtsp_transport tcp -i "rtsp://127.0.0.1:29554/cam/$1" -t 2 -c copy out.mkv || true
  [ "$(ffprobe -v error -count_packets -show_entries stream=nb_read_packets -of csv=p=0 out.mkv)" -ge 50 ] && [ -z "$(ffmpeg -v error -i out.mkv -f null - 2>&1)" ]
}

./sightline run -config cfg.yaml >hub.log 2>&1 & HUB=$!; PIDS+=("$HUB")
check "starts over USB when both are there" "soon \"u['online'] and u['path']=='scrcpy'\""
check "RTSP carries the camera and decodes cleanly" "clean_video usb"
check "the UI gets the phone's cameras" "cams \"len(u['caps']['cameras'])==2 and u['controllable']\""
check "USB uses the wired bitrate" "tail -1 adb/server_cmds | grep -q '^R58TEST .*video_bit_rate=20000000'"

devices "$WIFI"; unplug "$CABLE"
check "unplugging moves to Wi-Fi" "soon \"u['online'] and u['path']=='wifi'\" && clean_video usb"
check "Wi-Fi uses the wireless bitrate" "tail -1 adb/server_cmds | grep -q '^192.0.2.7:5555 .*video_bit_rate=12000000'"
usb_cable; devices "$USB" "$WIFI"
check "plugging back in returns to USB" "soon \"u['online'] and u['path']=='scrcpy'\" && clean_video usb"

./fakecam -video v.h264 -usb 127.0.0.1:29701 >cam.log 2>&1 & APP=$!; PIDS+=("$APP")
check "gives way when the app connects" "soon \"a and a['online'] and not u['online']\" && clean_video default"
sleep 3 # longer than its pause check, to see that it stays away
check "stays paused while the app is online" "cams \"a['online'] and not u['online']\""
unplug "$APP"
check "takes over again when the app is gone" "soon \"u['online'] and not a['online']\" && clean_video default"

check "settings restart the camera with the new values" \
  "curl -s -X POST -d '{\"cmd\":\"set\",\"camera_id\":\"front\",\"fps\":24}' $API/api/cameras/usb/control | grep -q '\"ok\":true' && sleep 1 && soon \"u['online']\" && tail -1 adb/server_cmds | grep 'camera_facing=front' | grep -q 'camera_fps=24'"
check "bad settings are refused" "curl -s -X POST -d '{\"cmd\":\"set\",\"size\":\"1x1; reboot\"}' $API/api/cameras/usb/control | grep -q 'camera.size'"

kill "$HUB"
for _ in $(seq 40); do kill -0 "$HUB" 2>/dev/null || break; sleep 0.2; done
check "stops promptly" "! kill -0 $HUB 2>/dev/null"
sleep 0.5
check "leaves no camera session running on the phone" "[ \"\$(grep -c . adb/sessions 2>/dev/null)\" -gt 0 ] && ! xargs ps -o pid=,command= -p < <(paste -sd, adb/sessions) | grep -v defunct | grep ."
check "removes its port forwards" "[ \"\$(grep -c 'forward tcp:0' adb/calls)\" = \"\$(grep -c 'forward --remove' adb/calls)\" ]"
echo "--- hub log"; cat hub.log
$pass
