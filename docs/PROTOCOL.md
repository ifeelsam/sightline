# Sightline Wire Protocol (SWP) v1

The protocol between a **camera** (the phone app: Android today, iOS later) and
a **hub** (the homelab server, or the phone's own built-in server in standalone
mode). It is designed to be:

- **transport-agnostic**: it runs over any reliable, ordered byte stream —
  Wi-Fi TCP, USB through `adb reverse` (TCP), raw USB through Android Open
  Accessory (AOA bulk endpoints), or iPhone USB through usbmuxd (TCP);
- **multipath**: a camera connects over every available path at once; one is
  *primary* (carries media), the others are *standby* (heartbeats only);
- **resumable**: every media message has a sequence number and the camera
  keeps a small buffer, so a path switch resends what was in flight instead of
  losing it;
- **cheap**: an 8-byte header, binary media, JSON only for rare control
  messages. Media is never re-encoded by the hub.

All integers are big-endian. "JSON" payloads are UTF-8 JSON objects.

## 1. Framing

Every message is:

| bytes | field  | meaning                          |
|------:|--------|----------------------------------|
| 1     | type   | message type (below)             |
| 1     | flags  | type-specific, 0 if unused       |
| 2     | rsv    | 0                                |
| 4     | length | payload length, max 32 MiB       |
| n     | payload|                                  |

A receiver closes the connection on an unknown type, a length above the
limit, or a malformed payload. Unknown JSON keys are ignored (forward
compatibility).

| type | name        | direction      | payload |
|-----:|-------------|----------------|---------|
| 0x01 | HELLO       | camera → hub   | JSON |
| 0x02 | WELCOME     | hub → camera   | JSON |
| 0x03 | CONTROL     | hub → camera   | JSON |
| 0x04 | EVENT       | camera → hub   | JSON |
| 0x10 | MEDIA       | camera → hub   | binary, §4 |
| 0x20 | PING        | both           | 8-byte nonce + 8-byte sender clock (µs) |
| 0x21 | PONG        | both           | the PING payload echoed |
| 0x30 | FILE_OFFER  | camera → hub   | JSON |
| 0x31 | FILE_ACCEPT | hub → camera   | JSON |
| 0x32 | FILE_CHUNK  | camera → hub   | binary, §6 |
| 0x33 | FILE_DONE   | camera → hub   | JSON |
| 0x34 | FILE_ACK    | hub → camera   | JSON |
| 0x7f | BYE         | both           | JSON `{"reason": "..."}` |

## 2. Connecting

The camera dials the hub (Wi-Fi: hub address from mDNS `_sightline._tcp`, a
QR code or manual entry; USB/ADB: `adb reverse tcp:7701 tcp:7701` then dial
`127.0.0.1:7701`; AOA: the USB pipe is the connection). For iPhone over USB the
hub dials the camera through usbmuxd, on port 7701 of the phone, where the app
listens for connections from the cable only (127.0.0.1); after that the roles
are identical.

**AOA.** The hub introduces itself as manufacturer `Sightline`, model `Hub`.
The cable has no "connect", so either side may find leftovers of an earlier
connection in it:

- HELLO, and the WELCOME or BYE that answers it, start a new USB transfer. The
  hub skips transfers until one starts with a HELLO; the camera, having sent
  one, skips until one starts with WELCOME or BYE.
- A HELLO in the middle of a connection starts a new one.
- While waiting for a HELLO the hub sends a PING every 500 ms, which wakes a
  camera that is still reading for a connection that is gone.
- Transfers are at most 16 KiB and never consist of full packets only, because
  the receiver only gets a transfer when it ends with a packet that is not full.

The camera sends HELLO first:

```json
{
  "proto": 1,
  "device_id": "stable random id of this phone",
  "name": "Sam's phone",
  "platform": "android",
  "app_version": "0.1.0",
  "session": "id of the current capture session (changes when the encoder restarts)",
  "path": "usb-aoa | usb-adb | wifi | usbmux",
  "path_id": "random id of this connection",
  "token": "pairing token from a previous WELCOME, or empty",
  "pin": "hub pairing PIN, only when pairing over Wi-Fi",
  "last_seq": 123456
}
```

The hub answers WELCOME, or BYE and closes:

```json
{
  "proto": 1,
  "hub": "homelab",
  "hub_id": "stable id of this hub, also in the mDNS TXT record",
  "camera_id": "short id the hub uses in URLs",
  "role": "primary | standby",
  "resume_from": 123000,
  "token": "pairing token to store (only when newly paired)"
}
```

**Discovery.** The hub advertises `_sightline._tcp` over mDNS. The SRV record
points at the app port; the TXT record has `name`, `id` (the `hub_id` above),
`app_port` and `http_port`.

**Leaving.** A side that closes on purpose sends BYE first. When the hub says
BYE while restarting, the camera simply keeps reconnecting.

**Trust.** USB paths (AOA, and adb/usbmux connections arriving from the local
machine) are trusted: physical access is the pairing. A Wi-Fi connection must
carry a valid `token`, or the hub's pairing `pin`, after which the hub returns
a token the camera stores. When the hub refuses for lack of either, its BYE
reason starts with `pairing required`; the camera then asks the person for the
PIN instead of retrying. Wrong PINs are limited per address.

## 3. Paths, roles and resume

- The hub chooses roles. Preference: `usb-aoa` > `usb-adb` = `usbmux` > `wifi`.
- Only the **primary** path carries MEDIA and FILE messages. Standby paths
  carry PING/PONG, EVENT and CONTROL.
- Both sides PING every 500 ms on every path. A path with no message for
  2 s is dead.
- When the primary dies (socket error or timeout), the hub picks the best
  standby and sends it `CONTROL {"cmd":"set_role","role":"primary",
  "resume_from": N}` where N is the next sequence number it needs. When a
  better path appears (USB plugged back in), the hub promotes it the same way
  and demotes the old primary with `{"cmd":"set_role","role":"standby"}`.
- Paths are read independently, so the camera may see an older "primary" after
  a newer one. It remembers the last role of each path; when the path it is using
  is demoted or closes and another is still marked primary, it returns to that
  one and replays from its `resume_from`.
- On becoming primary the camera first resends the current codec configs
  (§4), then every buffered media message with `seq >= N`.
- If `N` is older than the camera's buffer (or the session changed), the
  camera sends `EVENT {"type":"discontinuity"}`, then configs, then resumes
  from the newest keyframe it holds. The hub tells viewers to resync.
- The camera's resume buffer is bounded by bytes (default 8 MiB) and always
  starts at a keyframe.
- The hub drops duplicate media (`seq` not greater than the last one received)
  so a replay overlap is harmless.

## 4. MEDIA

```
u8  track    0 = video, 1 = audio
u8  kind     0 = codec config, 1 = frame
u8  fflags   bit0 = keyframe (video), bit1 = end of stream
u8  rsv
u64 seq      session-wide, strictly increasing across both tracks
i64 pts      capture time in µs (camera monotonic clock, same clock for both tracks)
... data
```

- **Video config** (`kind 0`): Annex-B parameter sets (H.264: SPS+PPS; H.265:
  VPS+SPS+PPS). Sent at stream start, whenever they change, and before replays.
- **Video frame**: one access unit, Annex-B. Keyframes do not need to repeat
  the parameter sets.
- **Audio config**: AAC AudioSpecificConfig (2+ bytes).
- **Audio frame**: one raw AAC access unit (no ADTS header).

Before the first config of a track the camera sends
`EVENT {"type":"streams", ...}` (§5) describing codec, size, rate.

## 5. EVENT (camera → hub)

All events have `"type"`. Defined types:

- `streams`: `{"video":{"codec":"h264|h265","width":1920,"height":1080,
  "fps":30,"bitrate":20000000},"audio":{"codec":"aac","sample_rate":48000,
  "channels":1,"bitrate":128000} | null}`
- `state`: the full current camera state; sent on connect and after any
  change: `camera_id`, `size`, `fps`, `codec`, `bitrate`, `zoom`, `torch`,
  `focus` (`mode`, `distance`), `exposure` (`ev`, `lock`), `awb_lock`,
  `stabilization`, `mic`, `recording` (`state`, `since`, `file`, `bytes`),
  `battery` (%), `charging`, `temperature` (°C), `hot` (bool: too hot to go on
  like this), `uploads` (files still to be copied to the hub). `server/tools/fakecam` sends an example.
- `caps`: what the phone can do: cameras (id, facing, sizes, fps ranges, zoom
  range, torch, manual focus (distances are 1/metres, or 0 to 1 without a unit
  when `focus_metric` is false, as on iPhones), EV range, stabilization modes), codecs, max
  bitrate.
- `reply`: `{"id": <control id>, "ok": true|false, "error": "..."}`
- `discontinuity`: see §3.
- `recording`: `{"state":"recording|stopped","file":"name","bytes":n,
  "duration_ms":n}`
- `log`: `{"level":"info|warn|error","msg":"..."}`

## 6. CONTROL (hub → camera)

`{"id": 17, "cmd": "...", ...args}`; the camera answers with `EVENT reply`.

| cmd | args |
|-----|------|
| `set_role` | `role`, `resume_from` |
| `set` | any subset of: `camera_id`, `size` ("1920x1080"), `fps`, `codec`, `bitrate`, `keyframe_interval`, `zoom` (ratio), `torch` (bool), `focus` (`{"mode":"continuous\|auto\|manual\|locked","distance":d,"point":[x,y]}`, point in 0..1), `exposure` (`{"ev":n,"lock":bool}`), `awb_lock`, `stabilization` ("off\|on"), `mic` (bool), `audio_bitrate` |
| `keyframe` | — (request an IDR now) |
| `record_start` | `{"quality":"stream\|high\|max","upload":true}` record on the phone |
| `record_stop` | — |
| `snapshot` | `{"upload":true}` full-resolution JPEG, delivered as a file |
| `list_files` / `delete_file` | `{"name": "..."}` |

## 7. File transfer (phone recordings and snapshots)

1. camera → `FILE_OFFER {"file_id": 7, "name":"2026-12-30_154800.mp4",
   "kind":"recording|snapshot", "size": n, "sha256": "hex"}`
2. hub → `FILE_ACCEPT {"file_id": 7, "offset": k}` (k > 0 resumes a partial
   transfer; `"skip": true` if the hub already has it)
3. camera → `FILE_CHUNK`: `u32 file_id, u64 offset, data` (chunks ≤ 256 KiB)
   — sent on the primary path, interleaved with media at low priority.
4. camera → `FILE_DONE {"file_id": 7}`; hub verifies size and sha256 and
   answers `FILE_ACK {"file_id": 7, "ok": true}`. The camera may then delete
   its copy (setting `keep_after_upload`).

A hub that cannot store the file answers the offer with
`FILE_ACK {"file_id": 7, "ok": false, "error": "..."}`, never with `skip`.

A path switch interrupts a transfer; the camera simply offers it again and the
hub's `offset` resumes it.
