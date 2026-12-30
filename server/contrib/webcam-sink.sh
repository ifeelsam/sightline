#!/usr/bin/env bash
# Turn the network stream into a regular webcam on ANOTHER Linux computer, so
# Zoom, Meet, Discord, OBS and browsers see it as /dev/videoN.
#
#   sudo modprobe v4l2loopback video_nr=10 exclusive_caps=1 card_label="Sightline"
#   ./webcam-sink.sh rtsp://homelab:8554/sightline /dev/video10
#
# It reconnects by itself whenever the stream drops. Needs ffmpeg.
set -u
URL=${1:-rtsp://homelab:8554/sightline}
DEV=${2:-/dev/video10}

if [ ! -e "$DEV" ]; then
  echo "$DEV does not exist. Load v4l2loopback first:" >&2
  echo "  sudo modprobe v4l2loopback video_nr=${DEV#/dev/video} exclusive_caps=1 card_label=Sightline" >&2
  exit 1
fi

while true; do
  # TCP avoids packet loss on Wi-Fi; low-delay flags keep latency down.
  ffmpeg -hide_banner -loglevel warning \
    -rtsp_transport tcp -fflags nobuffer -flags low_delay -i "$URL" \
    -an -vf format=yuv420p -f v4l2 "$DEV"
  echo "stream ended; reconnecting in 2 s" >&2
  sleep 2
done
