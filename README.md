# Sightline

Use your phone as a camera for **OBS, video calls, recording (YouTube/X) and the browser**, over **USB and Wi-Fi at the same time**, so pulling the cable doesn't drop the stream.

- **Hub** (`server/`): one Go binary for your homelab. It receives phone cameras and serves them to browsers (live or smooth-delay playback), OBS (browser source or RTSP) and recordings. It also has an app-free mode that streams through USB debugging, with nothing installed on the phone.
- **Android app** (`android/`): streams the camera and microphone in the background, with full control from the browser. It can also record on the phone, and show its picture to browsers without a hub (turn it on in the app's settings).
- **iOS** later, using the same protocol (`docs/PROTOCOL.md`).

> Status: the hub and the first Android app work together in emulators. Not yet run on a real phone. See `docs/ROADMAP.md`.

## Hub quick start
```bash
cd server
./scripts/install.sh                 # builds, installs ~/.local/bin/sightline + systemd user service
systemctl --user enable --now sightline
sightline pin                         # PIN for changing settings and pairing phones over Wi-Fi
```
Open `http://<homelab>:7702`. Then either:
- **install the app** ([android/README.md](android/README.md)), which finds the hub by itself, or
- plug a phone in with USB debugging on: app-free mode streams it right away, with fewer controls.

`sightline doctor` explains what is wrong if nothing shows up.

### Ports
| Port | For |
|---|---|
| 7702 TCP | web page, OBS browser source |
| 8554 TCP | RTSP (OBS media source, VLC) |
| 7701 TCP | the phone app |
| 5353 UDP | mDNS, so phones find the hub |

Port taken by something else? Change it under `server:` in `~/.config/sightline/config.yaml` and restart the hub.

Watching is open to everyone on the network; changing anything needs the PIN. Do not expose these ports to the internet.

### Where to watch
`<camera>` is the id shown under *Use it* on the web page, or `default` for the first camera.

| Use | Where |
|---|---|
| Browser | `http://<homelab>:7702` |
| OBS, Browser source (easiest) | `http://<homelab>:7702/view/<camera>?clean=1&mode=live`, or `mode=delay&delay=2000` for the smoothest picture. Set the source to the video's size and tick *Control audio via OBS* for sound. |
| OBS, Media source | untick *Local file*, input `rtsp://<homelab>:8554/cam/<camera>` |
| VLC | *Media → Open Network Stream* (macOS: *File → Open Network*), `rtsp://<homelab>:8554/cam/<camera>`. No picture? Turn on *RTP over RTSP (TCP)* in the preferences. |

### Video calls
Add the camera to OBS as above, press *Start Virtual Camera*, then pick **OBS Virtual Camera** in Zoom, Meet or Teams.
- **Windows**: works after installing OBS.
- **macOS** (13 or newer): the first time, allow the OBS camera extension in System Settings, then restart the call app.
- **Linux**: install `v4l2loopback` first (Debian/Ubuntu: `sudo apt install v4l2loopback-dkms`; Fedora: from RPM Fusion).

OBS sends only the picture to calls, so keep using your computer's microphone there.

## Docs
- `docs/DECISIONS.md`: what was asked for and decided
- `docs/ARCHITECTURE.md`: how it fits together
- `docs/PROTOCOL.md`: phone ↔ hub wire protocol
- `docs/ROADMAP.md`: phases and tasks
- `docs/COMMIT_STRATEGY.md`: how to commit
- `CLAUDE.md`: instructions for Claude Code

## Development
```bash
cd server && go vet ./... && go test ./... && ./scripts/e2e-hub.sh
cd android && ./gradlew testDebugUnitTest && ./scripts/interop.sh
```
No phone needed: `tools/fakecam` acts as the app, `tools/fakephone` as the scrcpy server, and `scripts/fake-adb` as adb.

MIT licensed. Embeds scrcpy-server (Apache-2.0); see `NOTICE`.
