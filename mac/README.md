# Sightline for the Mac

Shows and controls the cameras of a hub in a native window: live picture with sound, camera settings, photos, recordings. It can also **be** the hub, so a phone can be plugged straight into the Mac. macOS 13 or newer.

Tested with fake phones and the real hub; not with a real phone yet.

## Install
There is no download yet: Apple's checks block apps that are not signed with a paid developer account. Building it takes a minute and needs Xcode and Go:

```bash
git clone https://github.com/ifeelsam/sightline && cd sightline
INSTALL=1 ./mac/scripts/build.sh
```

Then open Sightline from Applications and allow the local network. Run the same command after `git pull` to update.

## Use
- It finds the hub on your network by itself. Other hub, or not found? Use the menu at the bottom left. The address a phone shows in *Watch in a browser without a hub* works there too.
- Changing settings, photos and recording ask for the hub's PIN once (`sightline pin` shows it).
- **Click the picture** to focus there. **Hold the record button** to choose where to record: on the phone, on the hub, or both.
- Closing the window leaves the icon in the menu bar. *Quit* is there.

**The Mac as the hub**: turn on *Run a hub on this Mac* in the same menu. It runs while the app does. Recordings go to Movies › Sightline. A phone on Wi-Fi asks for the PIN shown in that menu; the cable needs none.
- iPhone: plug it in and open its Sightline app.
- Android: the cable needs USB debugging and `adb` (`brew install --cask android-platform-tools`). A phone with USB debugging on also streams without the Sightline app.
- Settings: `~/Library/Application Support/Sightline/config.yaml`, log: `hub.log` next to it.

For video calls use OBS and its virtual camera, see [the guide](../docs/GUIDE.md).

## Build and test
```bash
./scripts/test.sh                       # against the real hub with fake phones (H.264 and H.265), about half a minute
LOOK=/tmp/look PIN=off ./scripts/test.sh  # saves pictures of the window; ARGS="-open /recordings" for the other screen
./scripts/build.sh                      # build/Sightline.app
```
| File | Job |
|---|---|
| `HubAPI`, `HubModel` | the hub's web API; which hub, its cameras and files |
| `LiveStream` | `/ws/stream`: frames as the system's decoder wants them; reconnects |
| `Player`, `Sound` | the system's video layer, and AAC with little delay |
| `LocalHub` | runs the hub inside the app |
| `MainView`, `CameraView`, `ControlsView`, `FilesView` | the window |
