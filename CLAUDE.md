# CLAUDE.md: working on Sightline

Read these first, in order:
1. `docs/DECISIONS.md`: what the owner (Sam) asked for and the choices already made. Do not reopen them without asking him.
2. `docs/ARCHITECTURE.md`: how the pieces fit.
3. `docs/PROTOCOL.md`: the phone ↔ hub wire protocol. The Android and iOS apps must follow it exactly.
4. `docs/ROADMAP.md`: the phases. **Work phase by phase, task by task, in order**, and tick tasks off in that file as you finish them.
5. `docs/COMMIT_STRATEGY.md`: how to commit. Follow it for every commit.

## Priorities (in this order)
1. **Uninterruptible**: a stream must survive cable pulls, Wi-Fi drops, hub restarts and app restarts with as little gap as possible.
2. **Lean on memory**: bounded buffers everywhere; never decode or re-encode video on the hub; no per-frame allocations you can avoid on the phone.
3. **Easy to use**: zero-config where possible (USB just works, PIN only for Wi-Fi pairing and controls), plain-language errors, `sightline doctor` explains problems.
4. **iOS later**: keep anything platform-specific behind the protocol; the hub must not care which app is on the other end.

## Ground rules
- **Server (Go, `server/`)**: standard library only. No third-party modules (keeps the binary lean and builds offline). Go 1.24.
- **Android (`android/`)**: Kotlin, Camera2 and MediaCodec directly (no CameraX), minimal AndroidX, no networking libraries. minSdk 29, target the latest SDK; the owner's phone runs Android 13–14.
- **Web UI (`server/internal/web/ui/`)**: plain HTML/CSS/ES modules, no build step, no frameworks. The standalone modes of the Android and iPhone apps ship the same files.
- Ask Sam (the owner) before changing protocol semantics, ports, or anything in DECISIONS.md. Make reasonable calls yourself on internals, and record notable ones in DECISIONS.md.
- Keep user-facing text plain and short (logs, UI, errors).

## Build and test (must pass before every commit)
```bash
cd server
gofmt -l .            # must print nothing
go vet ./...
go test ./...         # unit tests; MP4 tests need ffmpeg/ffprobe
./scripts/e2e-hub.sh  # whole hub against the fake phone app (needs ffmpeg, curl, python3, Node 22.7+)
./scripts/e2e-app-free.sh  # app-free mode against a fake adb and phone
```
Tools for testing without a phone:
- `server/tools/fakecam`: fake **Sightline app** (protocol client, multipath, controls, audio).
- `server/tools/fakephone`: fake **scrcpy server** for app-free mode (`sightline run -debug-source`).
- `server/scripts/fake-adb`: fake `adb` for testing USB/Wi-Fi selection in app-free mode.
- `android/scripts/usb-emulator.sh`: USB without debugging (accessory mode) in an Android 17 emulator, with the real app and the hub inside it.
- `android/scripts/emulator.sh`: the published or a new APK in an emulator against the real hub.
- `server/internal/camclient`: the reference camera implementation; **port its logic to Kotlin/Swift** (resume buffer, roles, replay).

Android (JDK 21, Android SDK, Go), when `android/` or the protocol changed:
```bash
cd android
./gradlew testDebugUnitTest lintDebug assembleRelease
./scripts/interop.sh   # the app's protocol client against the real hub
```
iPhone (Xcode, Go, ffmpeg), when `ios/` or the protocol changed:
```bash
cd ios
swift test
./scripts/interop.sh    # the app's protocol client against the real hub
./scripts/simulator.sh  # the whole app in the simulator; RUNTIME=iOS26.2 picks an iOS version
```
Mac app (Xcode, Go, ffmpeg), when `mac/` or the hub's web API changed:
```bash
./mac/scripts/test.sh   # against the real hub with fake phones; also runs the hub inside the app
./mac/scripts/build.sh  # mac/build/Sightline.app
```
GitHub Actions builds the signed APK (`.github/workflows/android.yml`). `android/README.md` explains the signing key and emulator testing.

## Not yet verified on real hardware
Nothing has run on a real phone yet; the Android app has only run in emulators (Android 14 and 17), and the iPhone app only in the simulator (iOS 26), which has no camera or microphone: `ios/Sightline/Media/Camera.swift` has never run. The Mac app has only seen fake phones. The web UI has been checked in Chromium only; Safari and Firefox are untested. Sam uses the browser source in OBS and it works (2026-12-31).
