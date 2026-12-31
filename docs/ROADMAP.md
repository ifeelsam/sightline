# Roadmap

Work top to bottom. Tick `[x]` as tasks land (in the same commit as the work). Each phase ends with a tag (`v0.N.0`) once its acceptance checks pass. If a task turns out wrong or unnecessary, strike it through with a one-line reason instead of deleting it.

---

## Phase 0: Hub core ✅ (done, `v0.1.0`)
- [x] Wire protocol spec (`docs/PROTOCOL.md`) and Go implementation (`internal/wire`)
- [x] Hub fan-out with GOP cache, lossy/lossless subscribers (`internal/hub`)
- [x] App ingest: multipath primary/standby, resume by seq, dedupe, pairing PIN/tokens, resumable file uploads (`internal/ingest`)
- [x] Reference camera client + fake app (`internal/camclient`, `tools/fakecam`)
- [x] MP4 recorder: fragmented while recording, faststart on stop, H.264/H.265 + AAC (`internal/mp4`, `internal/record`)
- [x] RTSP server with AAC (`internal/rtsp/server.go`)
- [x] Web: API, PIN login, WebSocket media, UI with live/delay modes, controls, recordings, OBS links (`internal/web`)
- [x] App-free mode (scrcpy over ADB) as a fallback camera that pauses while the app is online
- [x] `sightline` command (`run`, `init`, `doctor`, `pin`, `cameras`, `pair`), `adb reverse` keeper
- [x] Tests: unit tests, failover test (USB → Wi-Fi → USB, zero frames lost), `scripts/e2e-hub.sh`

## Phase 1: Hub hardening (target `v0.2.0`)
- [x] Open the UI in a real browser (Playwright + Chromium if installable, else ask Sam). Check that Live and Delay modes play, audio unmutes, controls render from caps, the recordings tab works, and the clean view suits OBS. Fix what's broken.
  - Checked in Chromium with the fake phone, on localhost (WebCodecs) and plain `http://` (MSE fallback). Not checked: OBS itself, Safari, Firefox, H.265.
- [x] Unit tests for `web` (auth: cookie signing, rate limit, PIN-off mode; API errors; WebSocket init/keyframe-first) and `record` (quota, recovery of `.part.mp4`, new file on codec change)
- [x] App-free mode end-to-end script again (the old `e2e.sh`/`failover.sh` were removed in the restructure): `tools/fakephone` + `scripts/fake-adb` → hub → check the "usb" camera via RTSP; plus pause/resume when `fakecam` connects and disconnects
- [x] mDNS advertisement `_sightline._tcp` (stdlib UDP multicast responder) so the app finds the hub with no typing; TXT: `name`, `app_port`, `http_port`, `id`
- [x] Hub identity: stable `hub_id` in data_dir; include it in WELCOME so a phone can tell hubs apart
- [x] `/api/pairings` list/revoke (PIN-protected) and a "Paired phones" section in the UI
- [x] Graceful shutdown: send BYE to cameras; stop recordings (done) and flush
- [x] Memory check: run 1080p30 + 3 WebSocket viewers + recording for 10 min with `fakecam`; record RSS in this file; fix anything above 60 MB
  - 2026-12-30, 1080p30 at 20 Mbit/s with sound: RSS peaked at **33.9 MB**, no frames dropped, all three viewers got every frame (macOS, arm64).
- [x] README: hub quick start, ports, OBS/VLC/call instructions per OS
- [x] CI workflow `server.yml`: gofmt, vet, test, `e2e-hub.sh` (ubuntu + ffmpeg)

**Acceptance**: CI green; UI verified in Chromium; 10-minute soak passes with the RSS noted.

## Phase 2: Android app MVP (target `v0.3.0`)
Kotlin, minSdk 29, Camera2 + MediaCodec, no CameraX, no network libraries. Package `dev.ifeelsam.sightline`.
- [x] Gradle project in `android/` (version catalog, a single `app` module); copy `server/internal/web/ui/**` into `assets/ui` at build time (Gradle Copy task, nothing duplicated in git)
- [x] GitHub Actions `android.yml`: build release APK on every push, sign it with a keystore stored as repo secrets (`ANDROID_KEYSTORE_B64`, `ANDROID_KEYSTORE_PASSWORD`, `ANDROID_KEY_ALIAS`, `ANDROID_KEY_PASSWORD`; the README explains how Sam creates them once), and upload as an artifact; attach to GitHub Releases on tags
- [x] Capture: Camera2 session with an encoder input surface (and a preview surface when the app is visible); fixed AE target FPS range `[fps,fps]`; orientation handled on the GPU (raw video has no rotation tag)
- [x] Encode: MediaCodec H.264 (H.265 if supported), CBR/VBR, keyframe interval, `request-sync-frame` for `keyframe`; send codec config as Annex-B
- [x] Audio: AudioRecord → MediaCodec AAC-LC 48 kHz mono 128 kbps; ASC from the codec's csd-0
- [x] Protocol client: port `camclient` (session id, global seq, 8 MiB resume buffer starting at a keyframe, roles, replay, ping 500 ms / dead 2 s); one sender thread per path, reading straight from the resume buffer; file transfer
- [x] Paths: USB via `127.0.0.1:7701` (works when the hub has set up `adb reverse`), Wi-Fi via hub address (NSD discovery of `_sightline._tcp` + manual entry); always keep both up
- [x] Pairing: PIN entry when the hub refuses Wi-Fi; token stored in encrypted prefs
- [x] Controls: `set` (camera_id, size, fps, codec, bitrate, zoom, torch, focus incl. tap point, exposure EV/lock, AWB lock, stabilization, mic), `keyframe`; send `caps` and `state` (incl. battery, charging, temperature)
- [x] Foreground service (type camera|microphone) with persistent notification (stream state, path, stop button); wake lock; start on app launch and from a Quick Settings tile
- [x] UI: one screen with the preview, connection status per path, hub picker, settings; plain language
- [x] Emulator check (Android 14 and 17) against the real hub
  - 2026-12-30: recording on the hub while USB was cut 3 times: no video or audio frame missing. Also recovered from a hub restart, a killed app and another app taking the camera. The browser suite passes (WebCodecs and MSE). App memory is steady at about 82 MB.
  - Emulators cannot check: H.265, 60 fps, 4K, real autofocus, light and stabilization, the front camera when the phone is turned, mDNS over a real network, heat.
- [x] Signing key: Sam creates it and adds the four `ANDROID_*` secrets (steps in `android/README.md`)
- [ ] Test against the real hub with Sam's phone (ask him to run it; collect `adb logcat` if it fails)

**Acceptance**: the APK installs; the phone streams to the hub over USB with Wi-Fi standby; pulling the cable keeps the stream going (the hub log shows the switch); controls work from the web UI.

## Phase 3: Recording on the phone, snapshots, standalone mode (target `v0.4.0`)
- [x] `record_start/stop`: a second encoder on the GPU pipe, written as fragmented MP4 (crash-safe) and finished with MediaMuxer, at "high"/"max" quality (up to the sensor's best video size, 50–100 Mbit/s, stabilization on); save to app storage/MediaStore
- [x] Auto-upload finished recordings via FILE_OFFER (resumable; retry after reconnect); delete or keep per setting
- [x] `snapshot`: ImageReader JPEG at full resolution → upload as `kind: snapshot`
- [x] `recording` event with state, duration, bytes; shown in the web UI
- [x] Standalone mode: built-in HTTP + WebSocket server in the app serving `assets/ui` and the same API subset (`/api/info`, `/api/cameras`, `/ws/stream/{id}`, control, record (phone only), recordings list/download) with the same PIN rules; toggle in app settings
- [x] Thermal/battery guard: warn in `state` when hot; optional auto-reduce of fps/bitrate (off by default)

**Acceptance**: recording on the phone during a USB pull still uploads completely afterwards; a browser on the LAN can watch and control the phone with no hub running.

## Phase 4: USB without debugging (AOA) (target `v0.5.0`)
- [x] Hub: pure-Go usbfs driver (ioctls on `/dev/bus/usb`): detect Android phones, switch them to accessory mode (AOA v2, `accessory+adb` PID 0x2D01 so ADB/immich-relay keep working), bulk-pipe a `net.Conn` into `ingest.Handle(conn, "usb-aoa")`; udev rule from `sightline usb-rule`
- [x] Android: `UsbAccessory` intent filter (launches the app on plug-in, which also satisfies foreground-start rules), read/write bulk streams as a path
- [x] Prefer AOA over adb-reverse when both exist; document the one-time "always open Sightline" prompt
  - Tested with Android 17's own accessory driver in an emulator (`android/scripts/usb-emulator.sh`), on the emulator's Linux. Not checked: a real phone and cable, other phone makers.

**Acceptance**: with USB debugging **off**, plugging the phone in starts streaming over USB; immich-relay (debugging on) keeps working when it is on.

## Phase 5: Viewing and call extras (target `v0.6.0`)
- [x] HLS (fMP4 segments via `internal/mp4`) at `/hls/<id>/index.m3u8` for old browsers and players
- [x] Linux virtual webcam helper: `sightline webcam --device /dev/video10` (spawns ffmpeg to v4l2loopback; documented)
- [x] Windows/macOS: document OBS Virtual Camera (a helper of our own is not worth it, see DECISIONS)
- [x] Multi-camera grid view in the UI
- [ ] Optional motion-triggered recording. Tried from frame sizes on the hub: does not work at constant bitrate (see DECISIONS). The phone would have to detect it, which adds to the protocol: ask Sam

## Phase 6: iOS app (target `v0.7.0`)
- [x] Swift, AVFoundation capture, VideoToolbox H.264/HEVC, AAC; port `camclient`
- [x] Paths: Wi-Fi; USB via **usbmuxd**: the hub dials the phone (hub-side usbmuxd client in Go, `wire.PathUSBMux`); the app listens on a local port
- [x] Same controls/caps/state; recording + upload
- [x] Standalone mode (serve the web page from the iPhone)
- [ ] Try it on a real iPhone: camera, microphone, cable, turning the phone, heat

## Phase 7: Mac app (target `v0.8.0`)
- [x] Live picture with sound in a native window; finds the hub by itself
- [x] Camera controls, with the PIN; recording and photos
- [x] Recordings and photos: browse, play, save, delete
- [x] Menu bar app: a panel with the picture and the common controls; the window for the rest
- [x] Run the hub on the Mac itself, from the app
- [ ] Try it with a real hub and phone, on Wi-Fi and with the cable in the Mac

**Acceptance**: opening the app on a Mac in the same network shows the phone's picture without typing anything; with the hub turned on in the app, a phone plugged into the Mac streams without a homelab.

## Later / ideas
- AV1 when phones encode it widely · end-to-end encryption for Wi-Fi paths (Noise/TLS with the pairing token) · remote access via Tailscale docs · Home Assistant integration.
