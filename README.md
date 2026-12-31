# Sightline

Use your phone as a camera for **OBS, video calls, recording (YouTube/X) and the browser**, over **USB and Wi-Fi at the same time**, so pulling the cable doesn't drop the stream.

- **Hub** (`server/`): one Go binary for your homelab. It receives phone cameras and serves them to browsers (live or smooth-delay playback), OBS (browser source or RTSP) and recordings. It also has an app-free mode that streams through USB debugging, with nothing installed on the phone.
- **Android app** (`android/`): streams the camera and microphone in the background, with full control from the browser. It can also record on the phone, and show its picture to browsers without a hub (turn it on in the app's settings).
- **iPhone app** (`ios/`): the same over USB and Wi-Fi, but it has to stay open on the screen. Not tried on a real iPhone yet, and you [install it with Xcode](ios/README.md).
- **Mac app** (`mac/`): in the menu bar, with the live picture and the controls one click away, and a window for the rest. It can also [run the hub itself](mac/README.md).

> Status: early. The app has been tested mostly in emulators. See `docs/ROADMAP.md`.

## Install
**1. The hub**, on the computer that receives the camera. The same command updates it later.

**Linux** (also a Raspberry Pi): installs it, starts it, and prints the address to open and a PIN.
```bash
curl -fsSL https://raw.githubusercontent.com/ifeelsam/sightline/main/server/scripts/install.sh | sh
```
For phones on a cable, add what fits yours:

| | Debian, Ubuntu | Arch | Fedora |
|---|---|---|---|
| Android with USB debugging on | `sudo apt install adb` | `sudo pacman -S android-tools` | `sudo dnf install android-tools` |
| Android without it | `sightline usb-rule \| sudo sh` | same | same |
| iPhone | `sudo apt install usbmuxd` | `sudo pacman -S usbmuxd` | `sudo dnf install usbmuxd` |

**macOS**: the Mac app, which has the hub inside. Open Sightline from Applications, click its icon in the menu bar and turn on *Run a hub on this Mac*. It only needs Apple's command line tools (`xcode-select --install`).
```bash
curl -fsSL https://raw.githubusercontent.com/ifeelsam/sightline/main/server/scripts/install.sh | sh -s -- --mac-app
```
Only the hub, without the app: use the Linux command, then `~/.local/bin/sightline run`. Android phones on a cable need USB debugging and `brew install --cask android-platform-tools`.

**Windows** (new, not tried with a real phone): in PowerShell, install Go, then open a new PowerShell for the rest. Allow it in the firewall window for private networks. It runs until you close the window.
```powershell
winget install GoLang.Go
```
```powershell
go install github.com/ifeelsam/sightline/server/cmd/sightline@main
sightline run
```
Android phones on a cable need USB debugging and `winget install Google.PlatformTools`.

**2. The app on the phone**

- **Android** (10 or newer): download `sightline.apk` from the [releases page](https://github.com/ifeelsam/sightline/releases) on the phone and open it. Or from a computer, with USB debugging on:
  ```bash
  curl -fLO https://github.com/ifeelsam/sightline/releases/download/android-preview-6/sightline.apk
  adb install -r sightline.apk
  ```
- **iPhone** (iOS 16 or newer): [with Xcode on a Mac](ios/README.md).

**[The guide](docs/GUIDE.md)** covers the rest: connecting the phone, OBS, video calls, recording, using it without a hub, and fixing problems.

No app? Plug in a phone with USB debugging on, and the hub streams its camera right away, with fewer controls (Android 12 or newer).

### Ports
| Port | For |
|---|---|
| 7702 TCP | web page, OBS browser source |
| 8554 TCP | RTSP (OBS media source, VLC) |
| 7701 TCP | the phone app |
| 5353 UDP | mDNS, so phones find the hub |

Port taken by something else? Change it under `server:` in `~/.config/sightline/config.yaml` and restart the hub.

Watching is open to everyone on the network; changing anything needs the PIN. Do not expose these ports to the internet.

### Addresses
`<camera>` is the id shown under *Use it* on the web page, or `default` for the first camera.

| Use | Where |
|---|---|
| Browser | `http://<homelab>:7702` |
| OBS, Browser source | `http://<homelab>:7702/view/<camera>?clean=1&mode=live`, or `mode=delay&delay=2000` for the smoothest picture |
| OBS, Media source | `rtsp://<homelab>:8554/cam/<camera>` |
| VLC | *Media → Open Network Stream* (macOS: *File → Open Network*), `rtsp://<homelab>:8554/cam/<camera>`. No picture? Turn on *RTP over RTSP (TCP)* in the preferences. |
| TVs, old browsers, other players (HLS) | `http://<homelab>:7702/hls/<camera>/index.m3u8` |
| All cameras side by side | `http://<homelab>:7702/?grid=1&clean=1` |

## Docs
- `docs/GUIDE.md`: how to use it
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
