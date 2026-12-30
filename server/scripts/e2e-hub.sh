#!/usr/bin/env bash
# End-to-end test of the hub with the fake phone app (no phone needed):
# two paths (USB + Wi-Fi), audio, RTSP, PIN auth, controls, recording and the
# browser WebSocket. Needs Go, ffmpeg, ffprobe, curl, python3 and Node 22.7+.
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/.." && pwd)
WORK=$(mktemp -d)
PIDS=()
cleanup() { for p in "${PIDS[@]}"; do kill "$p" 2>/dev/null || true; done; wait 2>/dev/null || true; }
trap cleanup EXIT
cd "$ROOT"
go build -o "$WORK/sightline" ./cmd/sightline
go build -o "$WORK/fakecam" ./tools/fakecam
cd "$WORK"
ffmpeg -hide_banner -loglevel error -y -f lavfi -i testsrc2=size=1280x720:rate=30 -t 10 -c:v libx264 -preset veryfast -g 30 -bf 0 -pix_fmt yuv420p -f h264 v.h264
ffmpeg -hide_banner -loglevel error -y -f lavfi -i sine=frequency=440:sample_rate=48000 -t 10 -c:a aac -ac 1 -f adts a.aac
cat > cfg.yaml <<CFG
device:
  mode: off
server:
  http: "127.0.0.1:28080"
  rtsp: "127.0.0.1:28554"
  app: "127.0.0.1:27701"
  pin: "4321"
  data_dir: $WORK/data
CFG
API=http://127.0.0.1:28080
# wait_for TEXT: until the camera list contains it (a busy machine starts slowly).
wait_for() { for _ in $(seq 100); do curl -s $API/api/cameras | grep -q "$1" && return; sleep 0.2; done; echo "FAIL hub or camera did not start"; cat hub.log cam.log; exit 1; }
./sightline run -config cfg.yaml >hub.log 2>&1 & PIDS+=($!)
wait_for '\['
./fakecam -video v.h264 -audio a.aac -usb 127.0.0.1:27701 -wifi 127.0.0.1:27701 -pin 4321 >cam.log 2>&1 & PIDS+=($!)
wait_for '"kind":"usb-adb"'
wait_for '"kind":"wifi"'
sleep 1
pass=true
check() { if eval "$2"; then echo "PASS $1"; else echo "FAIL $1"; pass=false; fi; }
CAM=$(curl -s $API/api/cameras | python3 -c "import json,sys; print(json.load(sys.stdin)[0]['id'])")
check "camera online over USB with Wi-Fi standby" \
  "curl -s $API/api/cameras | python3 -c \"import json,sys; c=json.load(sys.stdin)[0]; p={x['kind']:x['primary'] for x in c['paths']}; assert c['online'] and p=={'usb-adb':True,'wifi':False}\""
timeout 20 ffmpeg -hide_banner -loglevel error -y -rtsp_transport tcp -i rtsp://127.0.0.1:28554/cam/$CAM -t 3 -c copy rtsp.mkv || true
check "RTSP carries H.264 + AAC and decodes cleanly" \
  "[ \"\$(ffprobe -v error -show_entries stream=codec_name -of csv=p=0 rtsp.mkv | tr '\n' ' ')\" = 'h264 aac ' ] && [ -z \"\$(ffmpeg -v error -i rtsp.mkv -f null - 2>&1)\" ]"
timeout 20 ffmpeg -hide_banner -loglevel error -y -i $API/hls/$CAM/index.m3u8 -t 4 -c copy hls.mkv || true
check "HLS carries H.264 + AAC and decodes cleanly" \
  "[ \"\$(ffprobe -v error -show_entries stream=codec_name -of csv=p=0 hls.mkv | tr '\n' ' ')\" = 'h264 aac ' ] && [ \$(ffprobe -v error -select_streams v -count_packets -show_entries stream=nb_read_packets -of csv=p=0 hls.mkv) -gt 100 ] && [ -z \"\$(ffmpeg -v error -i hls.mkv -f null - 2>&1)\" ]"
check "controls need the PIN" "curl -s -X POST -d '{\"cmd\":\"set\",\"zoom\":2}' $API/api/cameras/$CAM/control | grep -q PIN"
curl -s -c jar -X POST -d '{"pin":"4321"}' $API/api/login >/dev/null
check "controls reach the phone" "curl -s -b jar -X POST -d '{\"cmd\":\"set\",\"zoom\":2.5}' $API/api/cameras/$CAM/control | grep -q '\"ok\":true'"
curl -s -b jar -X POST -d '{"action":"start","where":"both"}' $API/api/cameras/$CAM/record >/dev/null
sleep 4
curl -s -b jar -X POST -d '{"action":"stop","where":"both"}' $API/api/cameras/$CAM/record >/dev/null
REC=$(ls data/recordings/*/*_hub.mp4 | head -1)
check "homelab recording has video + audio and decodes cleanly" \
  "[ \"\$(ffprobe -v error -show_entries stream=codec_name -of csv=p=0 $REC | tr '\n' ' ')\" = 'h264 aac ' ] && [ -z \"\$(ffmpeg -v error -i $REC -f null - 2>&1)\" ]"
check "browser WebSocket sends init + keyframe-first video + audio" "python3 - <<'PY'
import socket,base64,os,struct,json,time
s=socket.create_connection(('127.0.0.1',28080)); k=base64.b64encode(os.urandom(16)).decode()
s.sendall(f'GET /ws/stream/default HTTP/1.1\r\nHost: x\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: {k}\r\nSec-WebSocket-Version: 13\r\n\r\n'.encode())
f=s.makefile('rb')
while f.readline() not in (b'\r\n',b''): pass
def frame():
    h=f.read(2); n=h[1]&0x7f
    if n==126: n=struct.unpack('>H',f.read(2))[0]
    elif n==127: n=struct.unpack('>Q',f.read(8))[0]
    return h[0]&0xf, f.read(n)
t=time.time(); init=None; v=a=0; firstkey=None
while time.time()-t<2:
    op,p=frame()
    if op==1 and json.loads(p)['type']=='init': init=json.loads(p)
    elif op==2:
        if p[0]==0:
            if firstkey is None: firstkey=bool(p[1]&1)
            v+=1
        else: a+=1
assert init and init['video']['codec'].startswith('avc1.') and init['audio']['codec']=='mp4a.40.2' and firstkey and v>30 and a>30, (init,v,a,firstkey)
PY"
check "MSE fallback builds MP4 that decodes cleanly" "node $ROOT/scripts/mse-dump.mjs ws://127.0.0.1:28080/ws/stream/default mse && \
  for t in video audio; do [ \$(ffprobe -v error -count_packets -show_entries stream=nb_read_packets -of csv=p=0 mse-\$t.mp4) -gt 30 ] && [ -z \"\$(ffmpeg -v error -i mse-\$t.mp4 -f null - 2>&1)\" ] || exit 1; done"
echo "--- hub log"; cat hub.log
$pass
