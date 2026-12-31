# Using Sightline

Turn a phone into a camera for the browser, OBS and video calls. There are two ways:

- **With a hub** (recommended): a small program on a computer at home. The stream survives a pulled cable, works in OBS, and recordings are copied to the computer.
- **Without a hub**: the phone shows its picture to browsers by itself. See [Without a hub](#without-a-hub).

## 1. Install the hub
On the Linux computer that will receive the camera, as your normal user (no `sudo`):

```bash
curl -fsSL https://raw.githubusercontent.com/ifeelsam/sightline/main/server/scripts/install.sh | sh
```

It builds the hub, starts it, and prints the address and the **PIN**. The same command updates it later; settings and recordings are kept.

- **USB debugging on?** Then the cable also needs `adb`: `sudo apt install adb` (Debian/Ubuntu) or `sudo pacman -S android-tools` (Arch).
- **Keep it running while you are logged out**: `sudo loginctl enable-linger $USER`
- **On a Mac**, use [the Mac app](../mac/README.md) instead: turn on *Run a hub on this Mac* in it. It also shows the cameras of a hub elsewhere.
- **On Windows**, see [the README](../README.md#install).

Open `http://localhost:7702` on that computer. From any other device, use the computer's address instead of `localhost`, for example `http://192.168.1.10:7702`. `hostname -I` shows the address.

## 2. Connect the phone
1. On the phone (Android 10 or newer), download `sightline.apk` from the newest entry on the [releases page](https://github.com/ifeelsam/sightline/releases) and open it. Android asks you to allow installing from your browser.
2. Open the app and allow the camera and microphone.
3. Connect it. Doing both is best: if the cable is pulled, Wi-Fi takes over.
   - **Wi-Fi**: the app finds the hub by itself and asks for its PIN once. Not found? Press **Hub**, then **Type an address**.
   - **USB**: run this once on the hub's computer, so the hub may use the USB port:
     ```bash
     sightline usb-rule | sudo sh
     ```
     Then plug the phone in. It asks to open Sightline: tick **Always** and press **OK**. From then on, plugging in starts the camera by itself. No PIN needed.

     With USB debugging turned on, the cable works through `adb` instead and does not need this.

The camera keeps running with the screen off. Stop it from the notification, the app, or the Quick Settings tile.

**iPhone**: [install the app with Xcode](../ios/README.md) (new, not tried on a real iPhone yet). For USB, the hub's computer needs `usbmuxd` (Debian/Ubuntu: `sudo apt install usbmuxd`, Arch: `sudo pacman -S usbmuxd`; macOS has it). Keep the app open: iOS stops the camera when you leave it or lock the phone. **Dim screen** saves the battery meanwhile.

## 3. Use it in OBS
1. On the web page, open the **Use it** tab and copy the first address under **OBS**. If OBS runs on another computer, open the web page there first, so the address is right for it.
2. In OBS, under **Sources**, press **+**, then **Browser**, then **OK**.
3. Paste the address into **URL**.
4. Set **Width** and **Height** to the video's size: `1920` × `1080` with the phone on its side, `1080` × `1920` upright. The size is in the **Camera** tab.
5. Tick **Control audio via OBS** to get the phone's sound in the mixer.
6. Press **OK**.

**It stutters?** Use the second address. It runs 2 seconds behind and plays smoother.

**Black, or no Browser source?** Add a **Media Source** instead, untick **Local File**, and paste the `rtsp://` address into **Input**.

## 4. Use it in Zoom, Meet, Teams or Discord
Set up OBS as above, press **Start Virtual Camera**, then pick **OBS Virtual Camera** in the call. It carries only the picture, so choose your microphone in the call as usual.

- **Windows**: works after installing OBS.
- **macOS** (13 or newer): the first time, allow the OBS camera extension in System Settings, then restart the call app.
- **Linux**: install `v4l2loopback` first (Debian/Ubuntu: `sudo apt install v4l2loopback-dkms`; Fedora: from RPM Fusion).

### Without OBS (Linux)
```bash
sightline webcam
```
The first time it tells you which commands create the virtual webcam. After that, pick **Sightline** as the camera in the call. It keeps a picture when the phone disconnects, so the call does not lose the camera. It needs `ffmpeg`.

- Is the hub another computer? `sightline webcam -url rtsp://HUB-ADDRESS:8554/cam/default`
- More than one phone? `sightline webcam -camera ID`, with the id from the web page's **Use it** tab.
- Another size? `sightline webcam -size 1920x1080`

## 5. Several phones, TVs and old browsers
- **Several phones**: press **All cameras** on the web page to see them side by side, and click one to open it. `http://HUB-ADDRESS:7702/?grid=1&clean=1` shows only the pictures, for a wall screen.
- **TVs, old browsers and other players**: use the HLS address in the **Use it** tab. It runs a few seconds behind.

## 6. Control the camera and record
Press **Unlock controls** on the web page and enter the PIN. Then you can change the lens, resolution, zoom, focus and light, take photos, and record:

- **On phone**: best quality. It keeps recording when the connection drops, and copies the file to the hub afterwards.
- **On homelab**: saves exactly what is streamed.

Files are in the **Recordings** tab, and on the computer in `~/.local/share/sightline/recordings`.

> The hub keeps up to **50 GB** and then deletes the oldest files. Change `max_gb` in the [settings](#change-a-port-or-another-setting) (`0` keeps everything).

## Without a hub
In the app, open **Settings** and turn on **Watch in a browser without a hub**. The app shows an address and a PIN. Open the address on any device on the same Wi-Fi, or on the phone's hotspot. The PIN is the phone's own, not the hub's.

While it is on, anyone on that network can watch and open your recordings, so turn it off on Wi-Fi you do not trust.

## Something is wrong
Start with these on the hub's computer:

```bash
systemctl --user status sightline
journalctl --user -u sightline -n 20 --no-pager
sightline doctor
```

| Problem | Try |
|---|---|
| "This site can't be reached" | Type the `http://` too. `localhost` only works on the hub's own computer. Check that the hub is running with the first command above. |
| It works on the hub's computer, but not from others | A firewall is blocking it. With ufw: `sudo ufw allow 7701,7702,8554/tcp` and `sudo ufw allow 5353/udp`. |
| "port is used by another program" | Change the port, see below. |
| The page is still on port 8080 | You installed before the port changed, and updates keep your settings. Change `http` to `":7702"`, see below. |
| `sightline: command not found` | Use `~/.local/bin/sightline`. |
| Forgot the PIN | `sightline pin` |
| The phone does not find the hub | Both must be on the same network; guest Wi-Fi often keeps devices apart. Or type the address in the app: **Hub**, then **Type an address**. |
| USB does not connect | Run `sightline doctor`. Try another cable, some only charge. With USB debugging on, unlock the phone and accept "Allow USB debugging". |
| The phone no longer offers file transfer on this computer | The hub is using the cable. Set `usb: false` under `server:`, see below. The camera then uses Wi-Fi, or the cable with USB debugging on. |
| "The camera is off. Tap to start it again." | Android stopped the app. Tap the notification. |
| No sound in the browser | Browsers start muted: click the picture or the speaker button. |

### Change a port or another setting
Edit `~/.config/sightline/config.yaml`, for example `http: ":7702"` under `server:`, then:

```bash
systemctl --user restart sightline
```

### Uninstall
```bash
systemctl --user disable --now sightline
rm ~/.local/bin/sightline ~/.config/systemd/user/sightline.service
```
Your settings stay in `~/.config/sightline`, and your recordings in `~/.local/share/sightline`. Delete those folders too if you do not need them.

## Safety
Anyone on your network can watch; changing anything needs the PIN. Do not open these ports to the internet.
