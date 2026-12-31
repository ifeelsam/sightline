#!/usr/bin/env bash
# The real app in a running Android emulator against the real hub: USB (adb
# reverse) and Wi-Fi, a pulled cable, turning, recording, photos, the phone's own
# web page, the background and a crash. Removes the app's data in the emulator.
# Needs Go, ffmpeg, python3 and Node 22. Build the app first (./gradlew
# assembleRelease) or give another APK. PORTS moves the ports, to test two
# emulators at once.
#   ./scripts/emulator.sh emulator-5554 [app.apk]
set -uo pipefail
cd "$(dirname "$0")/.."
serial="${1:?which emulator? see: adb devices}"
[[ $serial == emulator-* ]] || { echo "only for emulators" >&2; exit 1; }
APK=${2:-app/build/outputs/apk/release/app-release.apk}
APP=dev.ifeelsam.sightline
P=${PORTS:-340}
API=http://127.0.0.1:${P}80
PHONE=127.0.0.1:${P}02
WORK=$(mktemp -d)
HUB=
sh() { adb -s "$serial" shell "$@"; }
cleanup() {
  kill $HUB 2>/dev/null
  adb -s "$serial" reverse --remove tcp:7701 2>/dev/null; adb -s "$serial" forward --remove "tcp:${P}02" 2>/dev/null
  sh am force-stop $APP; adb -s "$serial" emu rotate-reset >/dev/null 2>&1
  [ -n "${KEEP:-}" ] && echo "files in $WORK" || rm -rf "$WORK"
}
trap cleanup EXIT

failed=0
check() { local what=$1; shift; if "$@"; then echo "PASS $what"; else echo "FAIL $what"; [ -f "${f:-}" ] && facts "$f"; failed=1; fi; }
facts() { echo "  $1: $(streams "$1") $(seconds "$1") s"; decode "$1" | head -5; }
# cam EXPRESSION: true once the Python expression about camera c holds (20 s).
cam() {
  for _ in $(seq 80); do
    curl -s $API/api/cameras | python3 -c "
import json,sys
c=json.load(sys.stdin)[0]; paths={p['kind']:p['primary'] for p in c['paths'] or []}; state=c.get('state') or {}; video=(c.get('streams') or {}).get('video') or {}
sys.exit(not ($1))" 2>/dev/null && return
    sleep 0.25
  done
  curl -s $API/api/cameras | cut -c1-3000; return 1
}
get() { curl -s $API/api/cameras | python3 -c "import json,sys; c=json.load(sys.stdin)[0]; print($1)"; }
control() { curl -s -b "$WORK/jar" -d "$1" "$API/api/cameras/$CAM/control" | grep -q '"ok":true'; }
arrives() { for _ in $(seq 80); do f=$(ls -t "$WORK"/data/recordings/*/$1 2>/dev/null | head -1); [ -n "$f" ] && { echo "$f"; return; }; sleep 0.25; done; return 1; }
streams() { ffprobe -v error -show_entries stream=codec_name,width,height -of csv=p=0 "$1" | tr '\n' ' '; }
decode() { ffmpeg -v repeat+error -err_detect explode -i "$1" -fps_mode passthrough -f null - 2>&1 | grep -v "non monotonically"; }
clean() { [ -z "$(decode "$1")" ]; }
seconds() { ffprobe -v error -show_entries format=duration -of csv=p=0 "$1"; }
screen() { sh 'uiautomator dump /data/local/tmp/ui.xml >/dev/null; cat /data/local/tmp/ui.xml' | tr '>' '\n'; }
# tap TEXT: the middle of the element with this text, once it is there.
tap() {
  local a b c d
  for _ in 1 2 3 4 5 6; do
    read -r a b c d < <(screen | grep -iE "text=\"($1)" | tail -1 | sed -E 's/.*bounds="\[([0-9]+),([0-9]+)\]\[([0-9]+),([0-9]+)\]".*/\1 \2 \3 \4/')
    [ -n "${d:-}" ] && { sh input tap $(((a + c) / 2)) $(((b + d) / 2)); return; }
    sleep 1
  done
  echo "  not on the screen: $1"; return 1
}
start() { sh am start -W -n $APP/.MainActivity >/dev/null; }
plug() { adb -s "$serial" reverse tcp:7701 "tcp:${P}01" >/dev/null; }

(cd ../server && go build -o "$WORK/" ./cmd/sightline) || exit 1
cat > "$WORK/cfg.yaml" <<CFG
device:
  mode: off
server:
  name: Testhub
  usb: false
  http: "127.0.0.1:${P}80"
  rtsp: "127.0.0.1:${P}54"
  app: "127.0.0.1:${P}01"
  pin: "4321"
  data_dir: $WORK/data
CFG
"$WORK/sightline" run -config "$WORK/cfg.yaml" >"$WORK/hub.log" 2>&1 & HUB=$!
disown
sh pm uninstall $APP >/dev/null 2>&1
adb -s "$serial" install "$APK" >/dev/null || exit 1
for p in CAMERA RECORD_AUDIO POST_NOTIFICATIONS ACCESS_LOCAL_NETWORK; do sh pm grant $APP android.permission.$p 2>/dev/null; done
sh logcat -c; sh input keyevent KEYCODE_WAKEUP; sh wm dismiss-keyguard; plug
start
check "streams over USB, paired by the cable" cam "paths=={'usb-adb':True} and c['fps']>10"
CAM=$(get "c['id']")
curl -s -c "$WORK/jar" -d '{"pin":"4321"}' $API/api/login >/dev/null

tap Hub && tap "Type an address" && sleep 1 && sh input text "10.0.2.2:${P}01" && tap Connect
check "Wi-Fi to a typed address needs no PIN after the cable" cam "paths=={'usb-adb':True,'wifi':False}"

both="video['codec']=='h264' and c['fps']>10"
live() { rm -f "$WORK/$1.mkv"; ffmpeg -v error -y -rtsp_transport tcp -i "rtsp://127.0.0.1:${P}54/cam/$CAM" -t 3 -c copy "$WORK/$1.mkv"; }
f=$WORK/live.mkv; live live
check "live stream is upright with sound and decodes cleanly" eval '[ "$(streams "$f")" = "h264,720,1280 aac " ] && clean "$f"'
gen=$(get "c['streams']['gen']")
adb -s "$serial" reconnect >/dev/null 2>&1 # cuts every connection through adb, like the cable
check "Wi-Fi takes over when the cable is pulled" cam "paths=={'wifi':True} and $both"
adb -s "$serial" wait-for-device; plug
check "back to USB when it is plugged in" cam "paths=={'usb-adb':True,'wifi':False} and $both"
check "viewers noticed neither" test "$(get "c['streams']['gen']")" = "$gen"

adb -s "$serial" emu rotate >/dev/null
check "turning the phone turns the picture" cam "video['width']==1280 and video['height']==720"
adb -s "$serial" emu rotate >/dev/null; adb -s "$serial" emu rotate >/dev/null; adb -s "$serial" emu rotate >/dev/null
check "and back" cam "video['width']==720"

control '{"cmd":"record_start","quality":"high","upload":true}'; check "starts recording on the phone" cam "state['recording']['state']=='recording'"
sleep 4
control '{"cmd":"set","size":"640x480","bitrate":2000000}'; check "the stream changes size meanwhile" cam "video['height']==640 and state['bitrate']==2000000"
control '{"cmd":"record_stop"}'
f=$(arrives '*.mp4'); check "the recording reaches the hub, whole and unaffected" eval '[ "$(streams "$f")" = "h264,720,1280 aac " ] && clean "$f" && [ "$(seconds "$f" | cut -d. -f1)" -ge 3 ]'
rm -f "$f"
control '{"cmd":"set","size":"1280x720"}'
control '{"cmd":"snapshot","upload":true}'
f=$(arrives 'snapshots/*.jpg'); check "a full-size photo reaches the hub, marked to be shown upright" eval '[ "$(ffprobe -v error -show_entries frame_side_data=rotation -of csv=p=0 "$f" | grep -o -- "-90")" = -90 ] && [ "$(streams "$f" | cut -d, -f2)" -ge 1280 ]'
check "both are in the phone's gallery" eval '[ "$(sh content query --uri content://media/external/file --projection _display_name:owner_package_name | grep -cE "(mp4|jpg), owner_package_name=$APP")" -ge 2 ]'

front=$(get "[x['id'] for x in c['caps']['cameras'] if x['facing']=='front'][0]"); back=$(get "c['state']['camera_id']")
control "{\"cmd\":\"set\",\"camera_id\":\"$front\"}"; check "switches to the front camera" cam "state['camera_id']=='$front' and $both"
control "{\"cmd\":\"set\",\"camera_id\":\"$back\"}"
control '{"cmd":"set","mic":false}'; check "mutes the microphone" cam "state['mic'] is False"

sh input keyevent KEYCODE_HOME; sleep 2; sh input keyevent KEYCODE_SLEEP; sleep 5
f=$WORK/dark.mkv; live dark
check "keeps streaming in the background with the screen off" eval '[ "$(streams "$f")" = "h264,720,1280 aac " ] && clean "$f" && cam "$both"'
sh input keyevent KEYCODE_WAKEUP; sh wm dismiss-keyguard; start

adb -s "$serial" forward "tcp:${P}02" tcp:7702 >/dev/null
phone() { curl -s -m 10 -b "$WORK/phonejar" "${@:2}" "http://$PHONE$1"; }
tap Settings && sleep 1 && tap "Watch in a browser" && tap Save && sleep 1
pin=$(screen | grep -oE "controls: [0-9]{6}" | cut -d' ' -f2)
check "the phone serves the web page itself" eval 'phone / | cmp -s - ../server/internal/web/ui/index.html'
check "browsers get its picture and sound" eval 'node ../server/scripts/mse-dump.mjs "ws://$PHONE/ws/stream/phone" "$WORK/own" && clean "$WORK/own-video.mp4" && clean "$WORK/own-audio.mp4" && [ "$(streams "$WORK/own-video.mp4")$(streams "$WORK/own-audio.mp4")" = "h264,720,1280 aac " ]'
unmute() { phone /api/cameras/phone/control -d '{"cmd":"set","mic":true}'; }
check "its controls need the PIN" eval 'unmute | grep -q PIN'
phone /api/login -c "$WORK/phonejar" -d "{\"pin\":\"$pin\"}" >/dev/null
check "and work with it" eval 'unmute | grep -q "\"ok\":true" && cam "state[\"mic\"]"'

kill $HUB; sleep 2; "$WORK/sightline" run -config "$WORK/cfg.yaml" >>"$WORK/hub.log" 2>&1 & HUB=$!
disown
check "streams again after the hub was restarted" cam "paths=={'usb-adb':True,'wifi':False} and $both"

control '{"cmd":"record_start","quality":"stream","upload":true}'; sleep 5
sh am force-stop $APP
check "the hub notices the app is gone" cam "not c['online']"
start
f=$(arrives '*.mp4'); check "a recording cut off by a crash is sent after the restart, and plays" eval 'clean "$f" && [ "$(seconds "$f" | cut -d. -f1)" -ge 2 ]'
check "reconnects by itself, settings kept" cam "paths=={'usb-adb':True,'wifi':False} and state['bitrate']==2000000"
[ $failed = 0 ] || { echo "--- hub log"; tail -30 "$WORK/hub.log"; sh logcat -d -s Engine Camera VideoEncoder AudioEncoder CameraService GlPipe AndroidRuntime | tail -30; }
exit $failed
