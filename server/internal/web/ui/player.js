import { MS, MsePlayer } from '/mse.js';

// Sightline player: WebSocket + WebCodecs, or MSE (mse.js) where the browser
// hides WebCodecs, which is every plain http:// page except localhost.
// mode "live": draw frames as soon as they decode (lowest latency).
// mode "delay": buffer `delayMs`, then play on the phone's timestamps (smooth).
// The delay buffer holds encoded frames; only the next DECODE_AHEAD_MS are decoded,
// because decoded frames are huge and hardware decoders stall when many are held.
const DECODE_AHEAD_MS = 200;
const WEBCODECS = 'VideoDecoder' in window;

export class Player {
  constructor(canvas, opts = {}) {
    this.canvas = canvas;
    this.ctx2d = canvas.getContext('2d', { alpha: false, desynchronized: true });
    this.mode = opts.mode || 'live';
    this.delayMs = opts.delayMs ?? 2000;
    this.on = opts.on || (() => {});
    this.pending = []; // delay mode: encoded frames waiting for their time
    this.queue = []; // delay mode: decoded frames waiting to be drawn
    this.sources = new Set(); // scheduled audio
    this.setMuted(opts.muted ?? true);
    this.closed = false;
    this.retry = 500;
    this.stats = { decoded: 0, dropped: 0, latencyMs: 0 };
    this._raf = this._raf.bind(this);
    requestAnimationFrame(this._raf);
  }

  static supported() { return WEBCODECS || !!MS; }

  connect(url) {
    this.url = url;
    this._open();
  }

  setMode(mode, delayMs) {
    this.mode = mode;
    if (delayMs != null) this.delayMs = delayMs;
    if (this.pending.length) this.waitKey = true;
    this._flushQueue();
    this.mse?.setMode(mode, this.delayMs);
  }

  setMuted(m) {
    this.muted = m;
    this._stopAudio();
    this.mse?.setMuted(m);
    if (!WEBCODECS) return;
    if (!m && !this.ac) this.ac = new AudioContext({ latencyHint: 'interactive' });
    if (this.ac) (m ? this.ac.suspend() : this.ac.resume());
  }

  close() {
    this.closed = true;
    this.ws?.close();
    this._resetDecoders();
    this.ac?.close();
  }

  _open() {
    if (this.closed) return;
    const ws = new WebSocket(this.url);
    ws.binaryType = 'arraybuffer';
    this.ws = ws;
    ws.onopen = () => { this.retry = 500; this.on('status', 'connected'); };
    ws.onclose = () => {
      this._resetDecoders();
      if (this.closed) return;
      this.on('status', 'reconnecting');
      setTimeout(() => this._open(), this.retry);
      this.retry = Math.min(this.retry * 2, 5000);
    };
    ws.onmessage = (ev) => {
      if (typeof ev.data === 'string') this._text(JSON.parse(ev.data));
      else this._binary(ev.data);
    };
  }

  _text(m) {
    if (m.type === 'init') this._init(m);
    else if (m.type === 'resync') { this.waitKey = true; this._flushQueue(); }
    else if (m.type === 'online') this.drawn = false; // report 'playing' again when it is back
    this.on(m.type, m);
  }

  _resetDecoders() {
    try { this.vdec?.state !== 'closed' && this.vdec?.close(); } catch {}
    try { this.adec?.state !== 'closed' && this.adec?.close(); } catch {}
    this.vdec = this.adec = null;
    this.mse?.close();
    this.mse = null;
    this._flushQueue();
    this.drawn = false;
  }

  _flushQueue() {
    for (const f of this.queue) f.close();
    this.queue = [];
    this.pending = [];
    this.base = null;
    this._stopAudio();
  }

  _stopAudio() {
    for (const s of this.sources) s.stop();
    this.sources.clear();
    this.audioBase = null;
  }

  _init(m) {
    this._resetDecoders();
    this.info = m;
    this.waitKey = true;
    if (!WEBCODECS) {
      this.mse = new MsePlayer(m, {
        mode: this.mode, delayMs: this.delayMs, muted: this.muted,
        onframe: (v) => { this.stats.latencyMs = this.mse.aheadMs; this._paint(v, v.videoWidth, v.videoHeight); },
        // Reconnecting starts over from a keyframe; pointless if the codec is unsupported.
        onerror: (msg, fatal) => { this.on('error', msg); if (!fatal) this.ws.close(); },
      });
      return;
    }
    this.vdec = new VideoDecoder({
      output: (f) => this._frame(f),
      error: (e) => { this.on('error', 'video decoder: ' + e.message); this.waitKey = true; this._reinitVideo(); },
    });
    this.vcfg = { codec: m.video.codec, optimizeForLatency: true, hardwareAcceleration: 'no-preference' };
    this.vdec.configure(this.vcfg);
    if (m.audio && 'AudioDecoder' in window) {
      const desc = Uint8Array.from(atob(m.audio.config), (c) => c.charCodeAt(0));
      this.adec = new AudioDecoder({ output: (a) => this._audio(a), error: () => { this.adec = null; } });
      try {
        this.adec.configure({ codec: m.audio.codec, sampleRate: m.audio.sample_rate, numberOfChannels: m.audio.channels, description: desc });
      } catch { this.adec = null; }
    }
  }

  _reinitVideo() {
    try { this.vdec = new VideoDecoder({ output: (f) => this._frame(f), error: () => {} }); this.vdec.configure(this.vcfg); } catch {}
  }

  _binary(buf) {
    const dv = new DataView(buf);
    const track = dv.getUint8(0), key = dv.getUint8(1) & 1;
    const pts = Number(dv.getBigInt64(2));
    const data = new Uint8Array(buf, 10);
    if (this.mse) {
      this.mse.push(track, key, pts, data);
    } else if (track === 0) {
      if (this.mode === 'live') {
        this.lastArrival = performance.now();
        this._decode({ key, pts, data });
      } else {
        this._buffer({ key, pts, data });
      }
    } else if (this.adec && this.adec.state === 'configured' && !this.muted) {
      this.adec.decode(new EncodedAudioChunk({ type: 'key', timestamp: pts, data }));
    }
  }

  _decode({ key, pts, data }) {
    if (this.vdec?.state !== 'configured') return;
    if (this.waitKey && !key) return;
    this.waitKey = false;
    // Live mode: if decoding falls behind, skip to the next keyframe.
    if (this.mode === 'live' && this.vdec.decodeQueueSize > 4 && !key) { this.stats.dropped++; this.waitKey = true; return; }
    this.vdec.decode(new EncodedVideoChunk({ type: key ? 'key' : 'delta', timestamp: pts, data }));
  }

  _buffer(chunk) {
    // Arrived after its time (a stall longer than the delay): buffer up again.
    if (this.base && this._target(chunk.pts) < performance.now()) this._rebase(chunk.pts);
    this.pending.push(chunk);
    // Too much buffered (a burst after a stall): jump to the newest keyframe.
    if (chunk.pts - this.pending[0].pts > (this.delayMs + 1500) * 1000) {
      const i = this.pending.findLastIndex((c) => c.key);
      if (i > 0) { this.pending.splice(0, i); this._rebase(chunk.pts); }
    }
    this._feed();
  }

  _feed() {
    const until = performance.now() + DECODE_AHEAD_MS;
    while (this.pending.length && this._target(this.pending[0].pts) <= until) this._decode(this.pending.shift());
  }

  // Restarts the delay clock so that `pts` plays one full delay from now.
  _rebase(pts) {
    this._stopAudio();
    this.base = { pts, t: performance.now() + this.delayMs };
  }

  // Maps a phone timestamp (µs) to performance.now() (ms).
  _target(pts) {
    if (!this.base) this.base = { pts, t: performance.now() + this.delayMs };
    return this.base.t + (pts - this.base.pts) / 1000;
  }

  _frame(f) {
    this.stats.decoded++;
    if (this.mode === 'live') { this._draw(f); return; }
    this.queue.push(f);
    // Background tabs do not draw: keep only the newest frame that is due.
    while (this.queue.length > 1 && this._target(this.queue[1].timestamp) <= performance.now()) this.queue.shift().close();
  }

  _raf() {
    if (this.closed) return;
    if (this.mode === 'delay') {
      this._feed(); // keep playing the buffer while the network is stalled
      const now = performance.now();
      let show = null;
      while (this.queue.length && this._target(this.queue[0].timestamp) <= now) {
        if (show) show.close();
        show = this.queue.shift();
      }
      if (show) this._draw(show);
    }
    requestAnimationFrame(this._raf);
  }

  _draw(f) {
    this._paint(f, f.displayWidth, f.displayHeight);
    if (this.lastArrival) this.stats.latencyMs = Math.round(performance.now() - this.lastArrival);
    f.close();
  }

  _paint(src, width, height) {
    const c = this.canvas;
    if (c.width !== width || c.height !== height) {
      c.width = width;
      c.height = height;
      this.on('size', { width, height });
    }
    this.ctx2d.drawImage(src, 0, 0);
    if (!this.drawn) { this.drawn = true; this.on('playing'); }
  }

  _audio(a) {
    const ac = this.ac;
    // A context the browser has not allowed to start yet would pile up audio.
    if (this.muted || ac?.state !== 'running') { a.close(); return; }
    const n = a.numberOfFrames, ch = a.numberOfChannels;
    const buf = ac.createBuffer(ch, n, a.sampleRate);
    for (let i = 0; i < ch; i++) {
      const tmp = new Float32Array(n);
      a.copyTo(tmp, { planeIndex: i, format: 'f32-planar' });
      buf.copyToChannel(tmp, i);
    }
    const pts = a.timestamp;
    a.close();
    let at;
    if (this.mode === 'delay') {
      at = ac.currentTime + (this._target(pts) - performance.now()) / 1000;
    } else {
      if (!this.audioBase || Math.abs(this.audioBase.drift) > 0.3) this.audioBase = { pts, t: ac.currentTime + 0.08, drift: 0 };
      at = this.audioBase.t + (pts - this.audioBase.pts) / 1e6;
      this.audioBase.drift = at - ac.currentTime - 0.08;
    }
    if (at < ac.currentTime) { if (this.mode === 'live') this.audioBase = null; return; }
    const src = ac.createBufferSource();
    src.buffer = buf;
    src.connect(ac.destination);
    src.onended = () => this.sources.delete(src);
    this.sources.add(src);
    src.start(at);
  }

  snapshot(type = 'image/png') {
    return new Promise((res) => this.canvas.toBlob(res, type, 0.95));
  }
}
