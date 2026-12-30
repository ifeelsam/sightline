# Sightline

Use your phone as a camera for **OBS, video calls, recording (YouTube/X) and the browser**, over **USB and Wi-Fi at the same time**, so pulling the cable doesn't drop the stream.

- **Hub** (`server/`): one Go binary for your homelab. It receives phone cameras and serves them to browsers (live or smooth-delay playback), OBS (browser source or RTSP) and recordings. It also has an app-free mode that streams through USB debugging, with nothing installed on the phone.
- **Android app** (`android/`, in progress): full camera control, phone-side high-quality recording that uploads automatically, and a standalone mode for use without a hub.
- **iOS** later, using the same protocol (`docs/PROTOCOL.md`).

> Status: hub core done and tested without a phone (Phase 0). Android app is next. See `docs/ROADMAP.md`.

## Hub quick start
```bash
cd server
./scripts/install.sh                 # builds, installs ~/.local/bin/sightline + systemd user service
systemctl --user enable --now sightline
sightline pin                         # PIN for changing settings and pairing phones over Wi-Fi
```
Open `http://<homelab>:8080`. Plug a phone in with USB debugging on, and app-free mode streams it right away.

| Use | Where |
|---|---|
| Browser | `http://<homelab>:8080` |
| OBS browser source | `http://<homelab>:8080/view/<camera>?clean=1&mode=live` (or `mode=delay&delay=2000`) |
| OBS media source / VLC | `rtsp://<homelab>:8554/cam/<camera>` |
| Video calls | OBS browser source → *Start Virtual Camera* (Windows, macOS, Linux) |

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
```
No phone needed: `tools/fakecam` acts as the app, `tools/fakephone` as the scrcpy server, and `scripts/fake-adb` as adb.

MIT licensed. Embeds scrcpy-server (Apache-2.0); see `NOTICE`.
