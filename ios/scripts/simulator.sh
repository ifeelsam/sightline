#!/usr/bin/env bash
# The real app in the iPhone simulator against the real hub: USB through a fake
# usbmuxd, Wi-Fi, settings, a pulled cable, recordings, photos, the phone's own
# web page and a crash. The picture is a test pattern, because the simulator has no camera.
# Needs Xcode, Go, ffmpeg, python3 and Node 22. KEEP=1 leaves the simulator for a look;
# RUNTIME and DEVICE choose another one, e.g. RUNTIME=iOS26.2.
set -uo pipefail
cd "$(dirname "$0")/.."
WORK=$(mktemp -d /tmp/sightline.XXXX) # short: a socket's path has a limit
APP=dev.ifeelsam.sightline
API=http://127.0.0.1:33080
PHONE=127.0.0.1:33702
DERIVED=${DERIVED:-build/simulator}
SIM=$(xcrun simctl create sightline-e2e "${DEVICE:-iPhone 17}" ${RUNTIME:+"$RUNTIME"}) || exit 1
PIDS=()
step() { echo "[$SECONDS s] $*"; }
cleanup() {
  kill "${PIDS[@]}" 2>/dev/null
  [ -n "${KEEP:-}" ] && { echo "simulator $SIM, files in $WORK"; return; }
  xcrun simctl shutdown "$SIM"; xcrun simctl delete "$SIM"; rm -rf "$WORK"
}
trap cleanup EXIT
# Ends a run that hangs and says what was busy: GitHub's own time limit loses the log.
perl -e '$| = 1; sleep $ARGV[1]; $SIG{TERM} = "IGNORE"; print "stopped after $ARGV[1] s; the biggest programs:\n";
  system("ps -Ao rss,%cpu,etime,comm -m | head -12; sysctl vm.swapusage"); system("pkill", "-P", $ARGV[0]); kill "TERM", $ARGV[0]' $$ "${LIMIT:-900}" &
PIDS+=($!); disown
curl() { command curl --max-time 20 "$@"; }
step "building the hub and the app"
(cd ../server && go build -o "$WORK/" ./cmd/sightline ./tools/fakeusbmuxd) || exit 1
xcodebuild -project Sightline.xcodeproj -scheme Sightline -sdk iphonesimulator -destination 'generic/platform=iOS Simulator' \
  -derivedDataPath "$DERIVED" ONLY_ACTIVE_ARCH=NO ARCHS="$(uname -m)" build >"$WORK/build.log" 2>&1 || { grep -E "error" "$WORK/build.log"; exit 1; }
step "starting the simulator"
xcrun simctl boot "$SIM"
cat > "$WORK/cfg.yaml" <<CFG
device:
  mode: off
server:
  name: Testhub
  http: "127.0.0.1:33080"
  rtsp: "127.0.0.1:33554"
  app: "127.0.0.1:33701"
  pin: "4321"
  data_dir: $WORK/data
CFG
plug() { "$WORK/fakeusbmuxd" -socket "$WORK/mux" -app 127.0.0.1:33711 >/dev/null 2>&1 & MUX=$!; disown; PIDS+=("$MUX"); }
plug
USBMUXD_SOCKET_ADDRESS="UNIX:$WORK/mux" "$WORK/sightline" run -config "$WORK/cfg.yaml" >"$WORK/hub.log" 2>&1 & PIDS+=($!)
disown
# The first start of a new iOS version takes minutes. perl, because macOS has no "timeout".
perl -e 'alarm 600; exec @ARGV' xcrun simctl bootstatus "$SIM" >"$WORK/boot.log" || { tail -5 "$WORK/boot.log"; echo "the simulator does not start"; exit 1; }
xcrun simctl install "$SIM" "$DERIVED/Build/Products/Debug-iphonesimulator/Sightline.app" || exit 1
step "running the checks"
launch() { xcrun simctl launch "$SIM" $APP -cablePort 33711 -testHub 127.0.0.1:33701 -testHeld 90 -standalone YES -webPort 33702 -webPin 246810 >/dev/null; }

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
# arrives PATTERN: prints the newest matching file once it is on the hub.
arrives() { for _ in $(seq 80); do f=$(ls -t "$WORK"/data/recordings/*/$1 2>/dev/null | head -1); [ -n "$f" ] && { echo "$f"; return; }; sleep 0.25; done; return 1; }
streams() { ffprobe -v error -show_entries stream=codec_name,width,height -of csv=p=0 "$1" | tr '\n' ' '; }
# clean FILE: every frame decodes. ffmpeg's null output also complains about frames a few ms apart, which is fine.
decode() { ffmpeg -v repeat+error -err_detect explode -i "$1" -fps_mode passthrough -f null - 2>&1 | grep -v "non monotonically"; }
clean() { [ -z "$(decode "$1")" ]; }
seconds() { ffprobe -v error -show_entries format=duration -of csv=p=0 "$1"; }

launch
check "streams over USB with Wi-Fi ready, paired by the cable" cam "paths=={'usbmux':True,'wifi':False} and c['fps']>25"
CAM=$(get "c['id']")
curl -s -c "$WORK/jar" -d '{"pin":"4321"}' $API/api/login >/dev/null
f="$WORK/live.mkv"
ffmpeg -v error -y -rtsp_transport tcp -i "rtsp://127.0.0.1:33554/cam/$CAM" -t 3 -c copy "$WORK/live.mkv"
check "live stream is upright 1080p with sound and decodes cleanly" eval '[ "$(streams "$WORK/live.mkv")" = "h264,1920,1080 aac " ] && clean "$WORK/live.mkv"' 
loud=$(ffmpeg -i "$WORK/live.mkv" -af volumedetect -vn -f null - 2>&1 | sed -n 's/.*mean_volume: -\([0-9]*\).*/\1/p')
check "the test tone is in it (-${loud:-?} dB)" test "${loud:-99}" -lt 25

gen=$(get "c['streams']['gen']")
kill "$MUX"
check "Wi-Fi takes over when the cable is pulled" cam "paths=={'wifi':True} and c['fps']>25"
plug
check "back to USB when it is plugged in" cam "paths=={'usbmux':True,'wifi':False} and c['fps']>25"
check "viewers noticed neither" test "$(get "c['streams']['gen']")" = "$gen"

control '{"cmd":"record_start","quality":"high","upload":true}'; check "starts recording on the phone" cam "state['recording']['state']=='recording'"
sleep 3
control '{"cmd":"set","size":"1280x720","bitrate":4000000}'; check "the stream changes size meanwhile" cam "video['width']==1280 and state['bitrate']==4000000"
control '{"cmd":"record_stop"}'
f=$(arrives '*.mp4'); check "the recording reaches the hub, whole and unaffected" eval '[ "$(streams "$f")" = "h264,1920,1080 aac " ] && clean "$f" && [ "$(seconds "$f" | cut -d. -f1)" -ge 3 ]'
rm -f "$f"
control '{"cmd":"set","size":"1920x1080"}'
control '{"cmd":"record_start","quality":"max","upload":true}'; sleep 3; control '{"cmd":"record_stop"}'
f=$(arrives '*.mp4'); check "records in 4K while streaming 1080p" eval '[ "$(streams "$f")" = "h264,3840,2160 aac " ] && clean "$f" && cam "video[\"width\"]==1920"'
rm -f "$f"
control '{"cmd":"snapshot","upload":true}'
f=$(arrives 'snapshots/*.jpg'); check "a photo reaches the hub" eval '[ "$(streams "$f")" = "mjpeg,1920,1080 " ]'

phone() { curl -s -b "$WORK/phonejar" "${@:2}" "http://$PHONE$1"; }
check "the phone serves the web page itself" eval 'phone / | cmp -s - ../server/internal/web/ui/index.html'
check "browsers get its picture and sound" eval 'node ../server/scripts/mse-dump.mjs "ws://$PHONE/ws/stream/phone" "$WORK/own" && clean "$WORK/own-video.mp4" && clean "$WORK/own-audio.mp4" && [ "$(streams "$WORK/own-video.mp4")$(streams "$WORK/own-audio.mp4")" = "h264,1920,1080 aac " ]'
check "its recordings can be opened there" eval 'phone "/files/$(phone /api/recordings | python3 -c "import json,sys; print([r[\"path\"] for r in json.load(sys.stdin) if r[\"kind\"]==\"recording\"][0])")" -o "$WORK/own.mp4" && clean "$WORK/own.mp4" && [ "$(streams "$WORK/own.mp4")" = "h264,3840,2160 aac " ]'
mute() { phone /api/cameras/phone/control -d '{"cmd":"set","mic":false}'; }
check "its controls need the PIN" eval 'mute | grep -q PIN'
phone /api/login -c "$WORK/phonejar" -d '{"pin":"246810"}' >/dev/null
check "and work with it" eval 'mute | grep -q "\"ok\":true" && cam "state[\"mic\"] is False"'

control '{"cmd":"set","camera_id":"front"}'
check "switches to the front camera" cam "video['width']==1280 and state['camera_id']=='front' and c['fps']>25"
check "refuses what the camera cannot do" eval '! control "{\"cmd\":\"set\",\"torch\":true}"'

control '{"cmd":"record_start","quality":"stream","upload":true}'; sleep 4
xcrun simctl terminate "$SIM" $APP
check "the hub notices the app is gone" cam "not c['online']"
launch
f=$(arrives '*.mp4'); check "a recording cut off by a crash is sent after the restart, and plays" eval 'clean "$f" && [ "$(seconds "$f" | cut -d. -f1)" -ge 2 ]'
check "settings survive the restart" cam "c['online'] and state['camera_id']=='front' and state['mic'] is False"
xcrun simctl io "$SIM" screenshot "$WORK/screen.png" >/dev/null 2>&1
[ $failed = 0 ] || { echo "--- hub log"; tail -30 "$WORK/hub.log"; xcrun simctl spawn "$SIM" log show --last 3m --predicate 'process == "Sightline" AND subsystem == ""' --style compact 2>/dev/null | tail -30; }
exit $failed
