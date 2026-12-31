#!/bin/bash
# Tests USB without debugging, with no phone: the hub runs inside an Android 17
# emulator (image google_apis_ps16k), whose kernel connects Android's own USB
# port to a virtual host port. Restarts the emulator's Android and removes the
# app's data there. Build the app first (./gradlew assembleRelease).
#   ./scripts/usb-emulator.sh emulator-5554
set -euo pipefail
cd "$(dirname "$0")/.."
serial="${1:?which emulator? see: adb devices}"
[[ $serial == emulator-* ]] || { echo "only for emulators" >&2; exit 1; }
app=dev.ifeelsam.sightline
tmp="$(mktemp -d)"; trap 'rm -rf "$tmp"; adb -s "$serial" forward --remove "tcp:${port:-0}" 2>/dev/null || true' EXIT
sh() { adb -s "$serial" shell "$@"; }
api() { curl -s "http://127.0.0.1:$port$1"; }
wait_for() { # what, seconds, command...
  local what=$1 n=$2; shift 2
  while ! "$@" >/dev/null 2>&1; do
    ((n-- > 0)) || { echo "FAIL $what"; sh 'tail -5 /data/local/tmp/usb/hub.log'; exit 1; }
    sleep 1
  done
  echo "PASS $what"
}
streaming() { api /api/cameras | grep >/dev/null '"path":"usb-aoa"'; }
offline() { api /api/cameras | grep >/dev/null '"online":false'; }
booted() { sh getprop sys.boot_completed | grep >/dev/null 1 && sh pm list features | grep >/dev/null usb.accessory; }

cat > "$tmp/phone.sh" <<'P'
# What a phone maker's init script does for USB, and a cable to pull.
G=/config/usb_gadget/g1; C=$G/configs/b.1; T=/data/local/tmp/usb
mode() { rm -f $C/f1; echo "" > $G/UDC; [ -z "$1" ] || { echo $2 > $G/idProduct; ln -s $G/functions/$1 $C/f1; echo dummy_udc.0 > $G/UDC; }; } 2>/dev/null
case $1 in
setup)
  setenforce 0; setprop sys.usb.configfs 2
  mkdir -p $G/strings/0x409 $C/strings/0x409 $G/functions/accessory.gs2 $G/functions/ffs.fakemtp /dev/usb-ffs/fakemtp
  echo 0x18d1 > $G/idVendor; echo EMULATOR > $G/strings/0x409/serialnumber; echo "Virtual phone" > $G/strings/0x409/product
  mountpoint -q /dev/usb-ffs/fakemtp || mount -t functionfs fakemtp /dev/usb-ffs/fakemtp
  # The emulator does not say that it can be an accessory.
  mkdir -p $T/perm; cp /vendor/etc/permissions/*.xml $T/perm/ 2>/dev/null
  echo '<permissions><feature name="android.hardware.usb.accessory" /></permissions>' > $T/perm/accessory.xml; chmod 644 $T/perm/*
  mount --bind $T/perm /vendor/etc/permissions ;;
watch) # do what Android asks for
  while true; do
    now=$(getprop sys.usb.config)
    if [ "$now" != "$last" ]; then
      last=$now
      case $now in *accessory*) mode accessory.gs2 0x2d00 ;; none) mode ;; *) mode ffs.fakemtp 0x4ee1 ;; esac
      setprop sys.usb.state "$now"
    fi
    sleep 0.1
  done ;;
plug) echo dummy_udc.0 > $G/UDC ;;
unplug) echo "" > $G/UDC ;;
esac
P
cat > "$tmp/config.yaml" <<'C'
device:
  mode: off
server:
  http: "127.0.0.1:7710"
  rtsp: ""
  app: "127.0.0.1:7799"
  data_dir: /data/local/tmp/usb/hub
C
for t in cmd/sightline tools/fakemtp; do
  (cd ../server && CGO_ENABLED=0 GOOS=linux GOARCH="$(sh uname -m | sed 's/aarch64.*/arm64/;s/x86_64.*/amd64/')" go build -o "$tmp/" "./$t")
done
adb -s "$serial" root >/dev/null; adb -s "$serial" wait-for-device; sleep 1
port="$(adb -s "$serial" forward tcp:0 tcp:7710)" # after root, which drops it
sh 'pkill sightline; pkill fakemtp; pkill -f "[p]hone.sh watch"; rm -rf /data/local/tmp/usb/hub; mkdir -p /data/local/tmp/usb' || true
adb -s "$serial" push "$tmp"/* /data/local/tmp/usb/ >/dev/null 2>&1
sh 'cd /data/local/tmp/usb; chmod 755 sightline fakemtp; sh phone.sh setup; (./fakemtp /dev/usb-ffs/fakemtp > mtp.log 2>&1 &); setprop sys.boot_completed 0; stop; start'
wait_for "Android restarts" 90 booted
adb -s "$serial" uninstall $app >/dev/null || true # forgets an earlier "Always open"
adb -s "$serial" install app/build/outputs/apk/release/app-release.apk >/dev/null
for p in CAMERA RECORD_AUDIO POST_NOTIFICATIONS ACCESS_LOCAL_NETWORK; do sh pm grant $app android.permission.$p; done
hub() { sh 'cd /data/local/tmp/usb; (./sightline run -config config.yaml > hub.log 2>&1 &)'; }
sh 'cd /data/local/tmp/usb; (sh phone.sh watch > /dev/null 2>&1 &)'
sleep 2; hub

tap() { # the middle of the element with this text
  sh 'uiautomator dump /data/local/tmp/usb/ui.xml >/dev/null; cat /data/local/tmp/usb/ui.xml' | tr '>' '\n' | grep "text=\"$1" | head -n 1 |
    sed -E 's/.*bounds="\[([0-9]+),([0-9]+)\]\[([0-9]+),([0-9]+)\]".*/\1 \2 \3 \4/' > "$tmp/at"
  read -r a b c d < "$tmp/at" && sh input tap $(((a + c) / 2)) $(((b + d) / 2))
}
wait_for "Android offers to open Sightline" 30 tap "Always open"
tap OK
wait_for "streams over USB without debugging" 15 streaming
sh 'cd /data/local/tmp/usb; sh phone.sh unplug'; wait_for "notices the pulled cable" 5 offline
sh 'cd /data/local/tmp/usb; sh phone.sh plug'; wait_for "streams again after plugging in" 15 streaming
sh 'pkill -9 sightline'; sleep 3; hub; wait_for "streams again after the hub was killed" 15 streaming
sh 'cd /data/local/tmp/usb; sh phone.sh unplug'; sh am force-stop $app; sh input keyevent KEYCODE_SLEEP; sleep 2
sh 'cd /data/local/tmp/usb; sh phone.sh plug'; wait_for "plugging in starts a stopped app, screen off" 15 streaming
sh 'pkill sightline; pkill -f "[p]hone.sh watch"; input keyevent KEYCODE_WAKEUP' || true
echo "all good"
