// Sightline player: WebSocket + WebCodecs. No dependencies.
// mode "live": draw frames as soon as they decode (lowest latency).
// mode "delay": buffer `delayMs`, then play on the phone's timestamps (smooth).
export class Player {
  constructor(canvas, opts = {}) {
    this.canvas = canvas;
    this.ctx2d = canvas.getContext('2d', { alpha: false, desynchronized: true });
    this.mode = opts.mode || 'live';
    this.delayMs = opts.delayMs ?? 2000;
    this.on = opts.on || (() => {});
    this.muted = opts.muted ?? true;
    this.queue = [];
    this.closed = false;
    this.retry = 500;
    this.stats = { decoded: 0, dropped: 0, latencyMs: 0 };
    this._raf = this._raf.bind(this);
    requestAnimationFrame(this._raf);
  }

  static supported() { return 'VideoDecoder' in window; }

  connect(url) {
    this.url = url;
    this._open();
  }

  setMode(mode, delayMs) {
    this.mode = mode;
    if (delayMs != null) this.delayMs = delayMs;
    this.base = null;
    this.audioBase = null;
    this._flushQueue();
  }

  setMuted(m) {
    this.muted = m;
    if (!m && !this.ac) this.ac = new AudioContext({ latencyHint: 'interactive' });
    if (this.ac) (m ? this.ac.suspend() : this.ac.resume());
  }

  close() {
    this.closed = true;
    this.ws?.close();
    this._resetDecoders();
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
    else if (m.type === 'resync') { this.waitKey = true; this.base = null; }
    this.on(m.type, m);
  }

  _resetDecoders() {
    try { this.vdec?.state !== 'closed' && this.vdec?.close(); } catch {}
    try { this.adec?.state !== 'closed' && this.adec?.close(); } catch {}
    this.vdec = this.adec = null;
    this._flushQueue();
    this.base = this.audioBase = null;
  }

  _flushQueue() {
    for (const f of this.queue) f.close();
    this.queue = [];
  }

  _init(m) {
    this._resetDecoders();
    this.info = m;
    this.waitKey = true;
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
    if (track === 0) {
      if (!this.vdec || this.vdec.state !== 'configured') return;
      if (this.waitKey && !key) return;
      this.waitKey = false;
      // Live mode: if decoding falls behind, skip to the next keyframe.
      if (this.mode === 'live' && this.vdec.decodeQueueSize > 4 && !key) { this.stats.dropped++; this.waitKey = true; return; }
      this.lastArrival = performance.now();
      this.vdec.decode(new EncodedVideoChunk({ type: key ? 'key' : 'delta', timestamp: pts, data }));
    } else if (this.adec && this.adec.state === 'configured' && !this.muted) {
      this.adec.decode(new EncodedAudioChunk({ type: 'key', timestamp: pts, data }));
    }
  }

  // Maps a phone timestamp (µs) to performance.now() (ms).
  _target(pts) {
    if (!this.base) {
      const lead = this.mode === 'delay' ? this.delayMs : 30;
      this.base = { pts, t: performance.now() + lead };
    }
    return this.base.t + (pts - this.base.pts) / 1000;
  }

  _frame(f) {
    this.stats.decoded++;
    if (this.mode === 'live') {
      this._target(f.timestamp);
      this._draw(f);
      return;
    }
    this._target(f.timestamp);
    this.queue.push(f);
    // Too much buffered (e.g. after a stall): re-anchor instead of lagging.
    if (this.queue.length > 1 && (this.queue[this.queue.length - 1].timestamp - this.queue[0].timestamp) / 1000 > this.delayMs + 1500) {
      this.base = null;
      while (this.queue.length > 1) this.queue.shift().close();
      this._target(this.queue[0].timestamp);
    }
  }

  _raf() {
    if (this.closed) return;
    if (this.mode === 'delay' && this.queue.length) {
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
    const c = this.canvas;
    if (c.width !== f.displayWidth || c.height !== f.displayHeight) {
      c.width = f.displayWidth;
      c.height = f.displayHeight;
      this.on('size', { width: c.width, height: c.height });
    }
    this.ctx2d.drawImage(f, 0, 0);
    if (this.lastArrival) this.stats.latencyMs = Math.round(performance.now() - this.lastArrival);
    f.close();
    if (!this.drawn) { this.drawn = true; this.on('playing'); }
  }

  _audio(a) {
    const ac = this.ac;
    if (!ac || this.muted) { a.close(); return; }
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
    src.start(at);
  }

  snapshot(type = 'image/png') {
    return new Promise((res) => this.canvas.toBlob(res, type, 0.95));
  }
}
