# Decisions

What the owner (Sam) asked for, and choices already made. Newest at the bottom of each section.

## Product
- **Name: Sightline** (renamed from the working name "phonecam" on 2026-12-30). Repo `ifeelsam/sightline`, binary `sightline`, Android package `dev.ifeelsam.sightline`, protocol "Sightline Wire Protocol (SWP)", mDNS `_sightline._tcp`.
- **Two pieces, one system**: a homelab **hub** (Go binary) *and* an **Android app**. The app also has a **standalone mode** (serves the web UI itself) for friends without a homelab.
- **Uses**: webcam for video calls; OBS / streaming; **recording videos for YouTube and X (Twitter)**; viewing in a browser.
- **Features for the first full version**: remote camera controls, recording + snapshots, audio (phone mic).
- **Recording**: offer all three: **on the phone** (best quality, file copied to the hub automatically), **on the homelab** (from the live stream), and **both**. Chosen per recording in the UI.
- **Playback**: two modes. **Live** (lowest latency, "RTC-like") and **Delay** (buffered 1–5 s, smoothest). Both are available to browsers and OBS.
- **Access**: **watching is open on the LAN; changing settings needs a PIN** (the same PIN pairs a phone over Wi-Fi). USB connections need no PIN (physical access is the pairing).
- **Call PCs**: Linux, macOS and Windows. Approach: OBS browser source + OBS Virtual Camera on all three; a lighter native path can come later (ROADMAP phase 5).
- **Priority**: lean on memory, easy to use, **as uninterruptible as possible**. Sam left the transport choice to us, with iOS support expected later.
- **Owner's phone**: Android 13–14, always plugged into the homelab over USB (which also runs [immich-relay](https://github.com/ifeelsam/immich-relay) over ADB on the same cable), on one fixed Wi-Fi network.

## Technical
- **Transport**: one framed protocol (docs/PROTOCOL.md) over any byte stream. Paths, best first: USB-AOA (planned) > USB via `adb reverse` > Wi-Fi. The phone connects over **all** paths at once; one is primary, the rest are hot standby. The phone keeps an 8 MiB resume buffer, so a path switch replays in-flight frames instead of losing them. iOS will use usbmuxd for USB.
- **Hub never re-encodes**. Fan-out is zero-copy, with a per-camera GOP cache (24 MiB cap) for instant start, and per-viewer bounded queues that skip to the next keyframe when a viewer falls behind.
- **Browsers**: raw Annex-B over WebSocket, decoded with **WebCodecs** (no WebRTC stack: too heavy for a stdlib-only server). Live = draw on decode; Delay = timestamp-scheduled playback with A/V sync.
- **Plain `http://` pages** (any LAN address that is not localhost) have no WebCodecs, because browsers limit it to secure pages. There the UI falls back to **MSE** (`mse.js`), chosen by Sam on 2026-12-30 over built-in HTTPS: no certificate warnings and nothing to set up, but Live runs about 0.25 s behind when muted and 0.6 s with sound (measured in Chromium).
- **OBS**: browser source (`/view/<id>?clean=1&mode=live|delay`) or the built-in **RTSP** server (`rtsp://hub:8554/cam/<id>`, TCP interleaved).
- **Recordings**: fragmented MP4 while recording (crash-safe), rewritten to **faststart MP4** on stop (what upload sites want). Interrupted recordings are recovered at startup.
- **App-free mode** (the original phonecam-relay: scrcpy server over ADB) stays as a fallback camera ("usb"). It **pauses automatically while an app camera is online**, so the two never fight over the camera.
- **Server is stdlib-only Go**. The proxy in the original build environment blocked Go module downloads, and it also keeps the binary lean.
- **APK builds in GitHub Actions** (private repo `ifeelsam/sightline`), with a fixed signing key so updates install over each other.
- **Camera frames go through the GPU** on the phone (camera → texture → encoder and preview). Raw video has no rotation tag, so this is what keeps the picture upright, and the preview can come and go without restarting the camera. The front camera is sent unmirrored.
- **Muting the microphone sends silence** and releases the mic, so streams and recordings keep their audio track.
- **Pairing tokens on the phone** are encrypted with an Android Keystore key directly (AndroidX's encrypted preferences are deprecated). The app has no backup: pairing belongs to one phone.
- **The Quick Settings tile opens the app to start the camera**, because Android only lets a visible app take it. Stopping needs no app.
- **The web page is on port 7702**, not 8080, which Sam uses for something else (2026-12-30). It sits next to the phone app's 7701.
- **Recording on the phone** uses its own encoder, so the live stream, its settings and the network cannot affect it. "High" keeps the stream's size at about half a bit per pixel; "biggest size" also switches the camera to its largest size with the same shape, which freezes the live picture for a moment. Always H.264, because it uploads everywhere.
- **Recordings and photos stay on the phone** (in the gallery) after they are copied to the hub, unless that is turned off in the app.
- **Standalone mode** is off until turned on in the app. It serves the hub's web page on port 7702, with the hub's rules: anyone on the same network can watch and open recordings, changing anything needs the PIN shown in the app. It answers on Wi-Fi, hotspot and cable, never on the mobile network or a VPN. At most 8 people can watch at once; a slow one skips to the newest picture.
- **Other web sites cannot open the live stream** through a visitor's browser: the hub and the app check where the page came from. A reverse proxy must pass on the original `Host` or `X-Forwarded-Host`.
- **USB without debugging only takes phones that have debugging off** (2026-12-31). Switching a phone to accessory mode makes it reconnect, which would cut ADB and immich-relay for a moment, and phones with debugging on already reach the hub over the cable. It is on by default (`server.usb`), Linux only, and needs `sightline usb-rule` once. A phone whose app does not answer within 30 s is left alone for 10 minutes, so replugging it gives file transfer back.
- **HLS is for players that know nothing better** (2026-12-31). One segment per second of video, 5 in the playlist, at most 32 MB in memory per camera, packaged only while somebody asks. No low-latency HLS: the browser stream already does that.
- **`sightline webcam` runs two `ffmpeg`s with the hub's command between them** (2026-12-31): one decodes, one feeds the virtual webcam. That way the webcam keeps its last picture while the phone or hub is away; call apps drop a webcam that goes silent. It is a separate command, so the hub itself still never decodes video.
- **Windows and macOS keep using OBS Virtual Camera** (2026-12-31). A webcam of our own there means a signed camera extension (macOS) or a Media Foundation camera (Windows 11), in Swift and C++, for something OBS already does.
- **No motion detection from frame sizes** (2026-12-31, measured). The idea was that frames grow when something moves. The app streams at constant bitrate, and there a little sensor noise already fills every frame: a person-sized object changed the sizes by 0.4 to 0.9 times, the wrong way. It only worked without noise or at constant quality. A recorder that misses movement is worse than none.
- **iPhones over USB go through usbmuxd** (2026-12-31), the service Apple's own tools use: the hub speaks its small protocol itself and dials port 7701 on the phone once a second until the app answers. Only phones on a cable count, not ones usbmuxd reaches over Wi-Fi, because the cable is the pairing. `server.usb` turns it off too.
- **iPhone app** (2026-12-31): iOS 16 or newer, so old phones can be cameras; Swift with AVFoundation and VideoToolbox, no other packages. It runs only while it is on screen, because iOS takes the camera away otherwise; a dimmed screen saves the battery. The camera hardware turns the picture, so there is no graphics code. Recordings go through Apple's file writer in one-second fragments (a crash loses at most the last second) and are in the Files app rather than Photos, which would not let the app read them back to copy them to the hub.
- **iPhone focus distances have no unit** (`focus_metric: false`): iOS does not say how far away the lens is focused.
- **The iPhone app only follows hub addresses on its own network** (2026-12-31). A hub from before the Docker fix announced nine addresses that exist only inside its computer.
- **Mac app** (2026-12-31, asked for by the owner): SwiftUI, macOS 13 or newer, no packages. It is a viewer that uses the hub's web API like the browser page does, so the hub needs nothing new, and it also works with a phone in standalone mode. The system's own video layer decodes, in hardware. It is a Swift package with a build script instead of an Xcode project. Calls keep using OBS Virtual Camera.
- **The Mac app is a menu bar app** (2026-12-31, asked for by the owner, like BetterDisplay): most things are in the panel under the icon; the window has the advanced settings and what needs room (recordings, big picture). It is in the Dock only while the window is open.
- **The hub inside the Mac app only uses phones over the cable in app-free mode** (`device.mode: usb`), so that it does not take a phone from the homelab over wireless debugging. It is off until turned on, runs only while the app does, and keeps its files apart from a hub installed by hand.
- **No co-author trailers in commits** (owner's request).
