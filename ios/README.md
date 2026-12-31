# Sightline for iPhone

Streams the phone's camera and microphone to the hub over USB and Wi-Fi at the same time. iOS 16 or newer (iPhone 8 and later).

**Not tried on a real iPhone yet.** Everything except the camera and microphone themselves is tested in the simulator.

## Install
There is no download: Apple only lets you install apps signed for your own phone. You need a Mac with Xcode and an Apple account (a free one works, but the app then has to be installed again every 7 days).

1. In `ios/`, create a file `Local.xcconfig` (git ignores it):
   ```
   DEVELOPMENT_TEAM = ABCDE12345
   PRODUCT_BUNDLE_IDENTIFIER = com.example.sightline
   ```
   The team id is under Xcode → Settings → Accounts. The second line is only needed if Xcode says the identifier is taken: use anything unique.
2. Plug in the iPhone and tap *Trust*. Turn on Settings → Privacy & Security → Developer Mode.
3. Open `Sightline.xcodeproj`, choose your iPhone at the top and press Run. With a free account, also allow yourself once under Settings → General → VPN & Device Management.
4. Allow the camera, the microphone and the local network. The app finds the hub by itself.

**USB**: plug the phone into the hub's computer and open the app. On Linux install the `usbmuxd` package once, on Windows iTunes; macOS has it built in. The cable pairs the phone.
**Wi-Fi only**: the app asks for the hub PIN once (`sightline pin` shows it). If it does not find the hub, press *Hub* → *Type an address*.

## What is different from Android
- **The app has to stay open.** iOS takes the camera away from apps that are not on screen, and when the phone is locked. *Dim screen* keeps it streaming with a black screen.
- Recordings and photos are in the Files app, under On My iPhone › Sightline.
- Watching without a hub works the same (Settings → *Watch in a browser without a hub*), also only while the app is open.

## Build and test
```bash
swift test                # the protocol client and settings, on the Mac itself
./scripts/interop.sh      # the client against the real hub, with a cable that gets pulled
./scripts/simulator.sh    # the whole app in the simulator against the real hub (about a minute)
```
The simulator has no camera, so the app shows a moving test pattern and a tone there. `Sightline/Core` has no user interface and no camera code; `Sightline/Media` is the camera, encoders and recorder; the rest is the app.
