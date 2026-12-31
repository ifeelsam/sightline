# Sightline for the Mac

Lives in the menu bar. A click on its icon opens a panel with the live picture, sound, photo, record and the settings used most: lens, size, frame rate, zoom, focus, exposure, light, microphone. The window has the rest: a big picture, the recordings, and bitrate, format, stabilization and locks. It can also **be** the hub, so a phone can be plugged straight into the Mac. macOS 13 or newer.

Tested with fake phones and the real hub; not with a real phone yet.

## Install
```bash
curl -fsSL https://raw.githubusercontent.com/ifeelsam/sightline/main/server/scripts/install.sh | sh -s -- --mac-app
```

It builds the app on your Mac in a minute or two, because Apple's checks block downloaded apps that are not signed with a paid developer account. It needs Apple's command line tools (`xcode-select --install`). The same command updates it; quit the app first. In a copy of the repository, `INSTALL=1 ./mac/scripts/build.sh` does the same.

Then open Sightline from Applications and allow the local network. The first time it opens its window; after that, look in the menu bar.

## Use
- It finds the hub on your network by itself. Other hub, or not found? Use the menu with the hub's name, at the bottom left. The address a phone shows in *Watch in a browser without a hub* works there too.
- Changing settings, photos and recording ask for the hub's PIN once (`sightline pin` shows it).
- **Click the picture** to focus there. **Hold the record button** to choose where to record: on the phone, on the hub, or both.
- In the panel, the buttons at the bottom right open the recordings, the window, and a menu with *Open at login* and *Quit*. Opening Sightline again from Applications also opens the window.
- The app is in the Dock only while its window is open, and takes the stream only while the panel or the window is open.

**The Mac as the hub**: turn on *Run a hub on this Mac* in the same menu. It runs while the app does. Recordings go to Movies › Sightline. A phone on Wi-Fi asks for the PIN shown in that menu; the cable needs none.
- iPhone: plug it in and open its Sightline app.
- Android: the cable needs USB debugging and `adb` (`brew install --cask android-platform-tools`). A phone with USB debugging on also streams without the Sightline app.
- Settings: `~/Library/Application Support/Sightline/config.yaml`, log: `hub.log` next to it.

For video calls use OBS and its virtual camera, see [the guide](../docs/GUIDE.md).

## Build and test
```bash
./scripts/test.sh                       # against the real hub with fake phones (H.264 and H.265), about half a minute
LOOK=/tmp/look PIN=off ./scripts/test.sh  # opens and closes the window and the panel, saves pictures of them
./scripts/build.sh                      # build/Sightline.app
```
| File | Job |
|---|---|
| `HubAPI`, `HubModel` | the hub's web API; which hub, its cameras and files |
| `LiveStream` | `/ws/stream`: frames as the system's decoder wants them; reconnects |
| `Player`, `Sound` | the system's video layer, and AAC with little delay |
| `LocalHub` | runs the hub inside the app |
| `PanelView` | what the menu bar icon opens |
| `MainView`, `CameraView`, `ControlsView`, `FilesView` | the window; the panel shares its parts |
| `WindowShown` | says when a window or the panel is really closed |
