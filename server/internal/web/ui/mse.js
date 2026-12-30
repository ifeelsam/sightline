// Fallback playback with Media Source Extensions, for plain http:// pages where
// browsers hide WebCodecs. The hub sends the MP4 headers in "init"; this file
// wraps each frame in its own MP4 fragment and keeps the <video> near the target.
const VIDEO_TIMESCALE = 90000; // as in internal/mp4
// Seconds kept buffered in live mode. Grows on every stutter, because how much a
// browser needs depends on its decoder and on whether sound is on.
const LIVE_LEAD = 0.15, LIVE_LEAD_MAX = 1;

export const MS = globalThis.MediaSource || globalThis.ManagedMediaSource;

// Annex-B access unit -> NAL units, without parameter sets (they are in the header).
export function nalus(codec, d) {
  const out = [];
  let start = -1;
  const add = (end) => {
    while (end > start && d[end - 1] === 0) end--;
    if (start < 0 || end <= start) return;
    const t = codec.startsWith('avc') ? d[start] & 0x1f : (d[start] >> 1) & 0x3f;
    const skip = codec.startsWith('avc') ? t >= 7 && t <= 9 : t >= 32 && t <= 35;
    if (!skip) out.push(d.subarray(start, end));
  };
  for (let i = 0; i + 2 < d.length; i++) {
    if (d[i + 2] > 1) { i += 2; continue; }
    if (d[i] === 0 && d[i + 1] === 0 && d[i + 2] === 1) { add(i); start = i + 3; i += 2; }
  }
  add(d.length);
  return out;
}

// One sample as moof+mdat. parts are concatenated, each after a 4-byte length if prefixed.
export function fragment(seq, time, duration, key, parts, prefixed) {
  const size = parts.reduce((n, p) => n + p.length + (prefixed ? 4 : 0), 0);
  const out = new Uint8Array(108 + size), dv = new DataView(out.buffer);
  let at = 0;
  const u32 = (...v) => { for (const x of v) { dv.setUint32(at, x); at += 4; } };
  const box = (n, name) => { u32(n); for (const c of name) out[at++] = c.charCodeAt(0); };
  box(100, 'moof');
  box(16, 'mfhd'); u32(0, seq);
  box(76, 'traf');
  box(16, 'tfhd'); u32(0x020000, 1); // default-base-is-moof, track 1
  box(20, 'tfdt'); u32(0x01000000, Math.floor(time / 2 ** 32), time >>> 0);
  box(32, 'trun'); u32(0x000701, 1, 108, duration, size, key ? 0x02000000 : 0x01010000);
  box(8 + size, 'mdat');
  for (const p of parts) {
    if (prefixed) u32(p.length);
    out.set(p, at);
    at += p.length;
  }
  return out;
}

// Turns one track's frames into fragments. Each frame waits for the next one, so
// its duration is exact: MSE drops everything up to a keyframe if it sees a gap.
export class Muxer {
  constructor(info, timescale) { this.info = info; this.timescale = timescale; this.seq = 0; }

  // us: time since the start of playback. Returns a fragment or null.
  push(us, key, data) {
    const next = { time: Math.round((us * this.timescale) / 1e6), key, data }, h = this.held;
    if (h && next.time <= h.time) return null;
    this.held = next;
    if (!h) return null;
    const video = this.timescale === VIDEO_TIMESCALE;
    return fragment(++this.seq, h.time, next.time - h.time, h.key, video ? nalus(this.info.codec, h.data) : [h.data], video);
  }
}

export function muxers(init) {
  return [new Muxer(init.video, VIDEO_TIMESCALE), init.audio && new Muxer(init.audio, init.audio.sample_rate)];
}

export class MsePlayer {
  // opts: mode, delayMs, muted, onframe(video), onerror(message, fatal)
  constructor(init, opts) {
    Object.assign(this, opts);
    this.buffering = true;
    this.liveLead = LIVE_LEAD;
    this.mux = muxers(init);
    this.tracks = this.mux.map((m) => m && { queue: [Uint8Array.from(atob(m.info.mp4), (c) => c.charCodeAt(0))] });
    const v = (this.video = document.createElement('video'));
    v.muted = this.muted;
    v.playsInline = true;
    v.disableRemotePlayback = true; // required by ManagedMediaSource
    v.onerror = () => this.closed || this.onerror('video player: ' + v.error?.message, false);
    v.onwaiting = () => {
      if (v.seeking) return; // our own jump, not a stutter
      if (this.buffering) return;
      if (this.mode === 'live') this.liveLead = Math.min(this.liveLead + 0.1, LIVE_LEAD_MAX);
      this.buffering = true;
      v.pause();
    };
    const ms = (this.ms = new MS());
    ms.onsourceopen = () => {
      try {
        // Both buffers must exist before the first append.
        this.tracks.forEach((t, i) => { if (t) t.sb = ms.addSourceBuffer(`${i ? 'audio' : 'video'}/mp4; codecs="${this.mux[i].info.codec}"`); });
      } catch { this.closed = true; this.onerror(`This browser cannot play ${init.video.codec} video. Try H264 in the camera settings.`, true); return; }
      for (const t of this.tracks) if (t) { t.sb.onupdateend = () => { this._tick(); this._pump(t); }; this._pump(t); }
    };
    v.src = this.url = URL.createObjectURL(ms);
    const draw = () => { if (this.closed) return; this.onframe(v); v.requestVideoFrameCallback(draw); };
    v.requestVideoFrameCallback(draw);
  }

  _pump(t) {
    if (this.closed || !t.sb || t.sb.updating || this.ms.readyState !== 'open') return;
    try {
      const b = t.sb.buffered, now = this.video.currentTime;
      if (b.length && now - b.start(0) > 20) t.sb.remove(0, now - 10); // keep memory bounded
      else if (t.queue.length) t.sb.appendBuffer(concat(t.queue.splice(0)));
    } catch (e) { this.onerror('video player: ' + e.message, false); }
  }

  push(track, key, pts, data) {
    if (this.closed) return;
    if (this.base == null) {
      if (track !== 0 || !key) return;
      this.base = pts;
    }
    const t = this.tracks[track];
    if (pts < this.base || !this.mux[track]) return;
    const f = this.mux[track].push(pts - this.base, key || track === 1, data);
    if (!f) return;
    t.queue.push(f);
    this._pump(t);
  }

  get lead() { return this.mode === 'live' ? this.liveLead : this.delayMs / 1000; }

  // Starts, catches up or re-buffers. Runs after every append, so it also works
  // in background tabs, where timers are throttled.
  _tick(snap = false) {
    const v = this.video, b = v.buffered;
    if (this.closed || !b.length) return;
    const start = b.start(b.length - 1), end = b.end(b.length - 1), live = this.mode === 'live';
    if (v.currentTime < start) v.currentTime = start;
    let ahead = end - v.currentTime;
    if (this.buffering && ahead < this.lead) return;
    this.buffering = false;
    // Jumping restarts the sound, so do it only when far behind. Do not catch up
    // with playbackRate either: with sound on it starves the player and stutters.
    if (ahead > this.lead + (live ? 0.85 : 1.5) || (snap && ahead > this.lead)) {
      v.currentTime = Math.max(start, end - this.lead);
      ahead = this.lead;
    }
    this.aheadMs = Math.round(ahead * 1000);
    if (v.paused) v.play().catch((e) => { if (e.name === 'NotAllowedError') v.muted = true; }); // sound needs a click first
  }

  setMode(mode, delayMs) {
    this.mode = mode;
    this.delayMs = delayMs;
    this.liveLead = LIVE_LEAD;
    this.buffering = true;
    if (mode === 'delay') this.video.pause();
    this._tick(true);
  }

  setMuted(m) { this.video.muted = m; }

  close() {
    this.closed = true;
    this.video.removeAttribute('src');
    this.video.load();
    URL.revokeObjectURL(this.url);
  }
}

function concat(list) {
  if (list.length === 1) return list[0];
  const out = new Uint8Array(list.reduce((n, p) => n + p.length, 0));
  let at = 0;
  for (const p of list) { out.set(p, at); at += p.length; }
  return out;
}
