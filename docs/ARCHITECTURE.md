# Architecture

```text
 PHONE (Android or iPhone app)                      HUB (homelab: one Go binary, `sightline run`)
 ┌──────────────────────────────┐                  ┌────────────────────────────────────────────────┐
 │ Camera2 ─► MediaCodec H.264/5│  USB (adb rev.)  │ ingest   ── multipath sessions, dedupe by seq,  │
 │ Mic ─► AAC                   │══════════════════│            promotion, pairing, file uploads     │
 │ protocol client              │  Wi-Fi (standby) │   │                                            │
 │  • resume buffer (8 MiB)     │──────────────────│   ▼                                            │
 │  • primary/standby paths     │  or USB-AOA      │ hub      ── per camera: GOP cache + fan-out     │
 │  • controls, state, caps     │                  │   │  ▲                                         │
 │  • file upload (recordings)  │                  │   │  └── relay (app-free mode: scrcpy via ADB)  │
 │ standalone mode: same web UI │                  │   ├──► web: UI, /ws/stream (WebCodecs), API    │
 └──────────────────────────────┘                  │   ├──► rtsp server (OBS media source, VLC)     │
                                                    │   ├──► record (MP4, faststart) + phone uploads │
                                                    │   └──► forward (optional push to RTSP server)  │
                                                    └────────────────────────────────────────────────┘
```

## Server packages (`server/internal/…`)
| package | role |
|---|---|
| `wire` | protocol framing and message types (docs/PROTOCOL.md) |
| `camclient` | reference **camera** implementation (spec for the apps; used by tests and `tools/fakecam`) |
| `ingest` | accepts app connections; multipath roles, resume, dedupe, pairing tokens, file transfer |
| `hub` | camera registry; zero-copy fan-out, GOP cache, lossy/lossless subscribers, state/caps/events |
| `relay` | app-free mode: ADB device selection (USB/Wi-Fi failover, mDNS), scrcpy session, controls |
| `adb`, `scrcpy` | adb CLI wrapper; embedded scrcpy-server v5.0.1 and its stream demuxer |
| `h26x`, `aac` | bitstream helpers: Annex-B, parameter sets, codec strings, avcC/hvcC, ADTS |
| `mp4` | fragmented MP4 writer + faststart rewrite (recordings and HLS) |
| `hls` | HLS playlist and segments for old browsers and TVs, packaged only while somebody watches |
| `record` | recording manager, recordings folder, quota, crash recovery |
| `rtsp` | RTSP **server** (read-only) and RTSP **publisher** (forward) |
| `web` | HTTP API, PIN auth (HMAC cookies, rate limit), WebSocket media, embedded UI |
| `aoa` | USB without debugging: finds phones, switches them to accessory mode, turns the cable into a `net.Conn` (Linux) |
| `usbmux` | iPhones over USB: dials the app through usbmuxd, turns the cable into a `net.Conn` |
| `mdns` | advertises the hub as `_sightline._tcp` so the app finds it |
| `config` | small YAML-subset config with validation |

`cmd/sightline` wires them together and keeps `adb reverse tcp:7701` alive for every USB phone, so the app reaches the hub over the cable with no setup.

## Android app
See the table in `android/README.md`. `Engine` owns the camera, the encoders and the protocol client, inside a foreground service.

## iPhone app
Same shape as the Android app: `Engine` owns the camera (`Media/`), the encoders and the protocol client (`Core/`). `Engine` lives only while the app is on screen. One serial queue takes pictures, encodes them and follows settings; the client has a sender and a reader thread per path. In the simulator a test picture replaces the camera.

## Mac app
A client of the web API, like the browser page (`mac/`). `LiveStream` turns `/ws/stream` into compressed frames for the system's video layer, which decodes in hardware. `LocalHub` runs the hub binary inside the app with `-until-stdin-closes`, so it ends with the app, also after a crash.

## Ports (defaults)
- `7702` web UI, API, browser streams
- `8554` RTSP
- `7701` phone app (Wi-Fi, and USB via `adb reverse`); on an iPhone the app itself listens there, for the cable only

## Failure handling
| failure | what happens |
|---|---|
| USB cable pulled | hub sees the primary path die (socket error or 2 s silence), promotes Wi-Fi with `resume_from`; phone replays from its buffer; viewers see no gap beyond the switch time |
| cable back | hub promotes USB again, demotes Wi-Fi; duplicates are dropped by seq |
| phone buffer overrun / encoder restart | `discontinuity` → viewers resync at the next keyframe |
| slow viewer | its queue overflows → it skips to the next keyframe; others unaffected |
| recorder | lossless queue (4096 frames); new file on codec change; fragmented file survives crashes |
| hub restart | phone reconnects every 500 ms; pairing tokens persist in `data_dir/pairings.json` |
| another app takes the phone's camera | sound continues; the app retries every second until it gets the camera back |
| app not running | app-free mode (scrcpy) takes over if USB debugging is on |

## Memory budget (targets)
- Hub: ~24 MiB worst-case GOP cache per camera, 256-frame queue per viewer (references, not copies), recorder index ~24 B/frame. Target RSS < 60 MB with one 1080p30 camera and a few viewers.
- Phone: 8 MiB resume buffer, encoder output buffers reused, one copy per frame, which the buffer owns. About 82 MB in total at 1080p30 (emulator).

## Browser playback
`/ws/stream/<id>` sends `init` (WebCodecs codec strings), then `[track u8][flags u8][pts i64 µs][data]` frames; keyframes carry SPS/PPS in-band. `player.js` decodes with WebCodecs. Live mode draws on decode and skips to keyframes when it falls behind. Delay mode anchors phone timestamps to the wall clock plus the delay, and schedules audio on the same clock.

Without WebCodecs (plain `http://`), `mse.js` plays the same WebSocket stream: `init` also carries an MP4 header per track (`mp4`, base64, from `internal/mp4`), and the browser wraps each frame in its own MP4 fragment. The picture is still drawn to the same canvas. Standalone mode must send those headers too.
