# Sightline for Android

Streams the phone's camera and microphone to the hub over USB and Wi-Fi at the same time. Android 10 or newer.

## Install
1. Download `sightline.apk` from the latest release (or the `sightline-apk` artifact of the newest *android* run under Actions).
2. Open it on the phone and allow installing from that source, or run `adb install -r sightline.apk`.
3. Open the app and allow the camera and microphone. It finds the hub by itself.

**USB**: plug the phone into the hub's computer and allow it to open Sightline (on the computer, run `sightline usb-rule | sudo sh` once). With USB debugging on it goes through `adb` instead. Either way pairs the phone.
**Wi-Fi only**: the app asks for the hub PIN once (`sightline pin` shows it). If it does not find the hub, press *Hub* → *Type an address*.

The camera keeps running with the screen off. Stop it from the notification, the app, or the Quick Settings tile.

## Signing key (once, by the owner)
Every APK must be signed with the same key, or updates will not install over the old version. Make the key on your own computer and **keep a backup of the file and password**: without them, the app has to be uninstalled before an update.

```bash
keytool -genkeypair -v -keystore sightline.jks -alias sightline -keyalg RSA -keysize 4096 -validity 10000 -dname CN=Sightline
base64 < sightline.jks | tr -d '\n' | gh secret set ANDROID_KEYSTORE_B64
gh secret set ANDROID_KEY_ALIAS --body sightline
gh secret set ANDROID_KEYSTORE_PASSWORD
gh secret set ANDROID_KEY_PASSWORD
```

The last two ask for a value: type the password you chose for `keytool`, the same one both times.

Then move `sightline.jks` out of the project folder to somewhere backed up (`.gitignore` skips it, but `git clean -fdx` would delete it). Until the secrets exist, builds get a throwaway signature and releases are refused.

## Build and test
Needs JDK 21, the Android SDK and Go.

```bash
./gradlew testDebugUnitTest lintDebug   # unit tests, with a scripted hub
./scripts/interop.sh                    # the protocol client against the real hub
./gradlew assembleRelease               # app/build/outputs/apk/release/app-release.apk
```

`./scripts/usb-emulator.sh emulator-5554` tests USB without debugging in an Android 17 emulator, with the hub running inside it.

`./scripts/emulator.sh emulator-5554` tests the rest in any emulator, against a hub on this computer: both paths, a pulled cable, turning, recording, photos, the phone's own web page, the background and a crash (about 2 minutes).

By hand: run a hub, then `adb reverse tcp:7701 tcp:7701` is the USB path, and the hub address `10.0.2.2` is the Wi-Fi path. Turn the phone with `adb emu rotate`.

## How it fits together
| File | Job |
|---|---|
| `link/CameraClient` | protocol client: both paths, roles, resume, file upload (port of `server/internal/camclient`) |
| `link/ResumeBuffer` | last 8 MiB of encoded media, replayed when the path changes |
| `link/Discovery` | finds hubs over mDNS |
| `link/WebServer` | standalone mode: the hub's web page and API, served by the phone |
| `media/Camera` | Camera2 session, and what each camera can do |
| `media/GlPipe` | draws camera frames upright into the encoder and the preview |
| `media/VideoEncoder`, `media/AudioEncoder` | MediaCodec H.264/H.265 and AAC |
| `media/Recorder`, `media/FragmentWriter`, `media/Mp4` | recording on the phone, readable even after a crash |
| `Library`, `Outbox` | files in the gallery, and copying them to the hub |
| `StreamSettings` | every setting, checked against the camera |
| `Engine` | ties these together; restarts whatever breaks |
| `CameraService`, `CameraTile`, `MainActivity` | background service, Quick Settings tile, the one screen |

If something fails: `adb logcat -s Engine Camera VideoEncoder AudioEncoder CameraService GlPipe Discovery Store AndroidRuntime`
