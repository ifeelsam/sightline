import { Player } from '/player.js';

const $ = (s) => document.querySelector(s);
const q = new URLSearchParams(location.search);
const clean = q.get('clean') === '1';
if (clean) document.body.classList.add('clean');

let info = {}, cams = [], cam = null, player = null, authed = false;
let tiles = null; // camera id -> its player and label, while all cameras are shown
let camState = null, camCaps = null, recStatus = null, online = false, soundHint = !clean;

function toast(msg, ms = 2500) {
  const t = $('#toast');
  t.textContent = msg;
  t.hidden = false;
  clearTimeout(toast.t);
  toast.t = setTimeout(() => (t.hidden = true), ms);
}

function overlay(text, click = false) {
  const o = $('#overlay');
  o.textContent = text;
  o.hidden = !text;
  o.classList.toggle('click', click);
}

async function api(path, opts = {}) {
  const r = await fetch(path, { headers: { 'Content-Type': 'application/json' }, ...opts });
  const body = await r.json().catch(() => ({}));
  if (r.status === 401) { authed = false; renderLock(); }
  if (!r.ok) throw new Error(body.error || r.statusText);
  return body;
}
const streamURL = (id) => `${location.protocol === 'https:' ? 'wss' : 'ws'}://${location.host}/ws/stream/${encodeURIComponent(id)}`;
const usesHLS = () => !$('#hls').hidden;
const control = (cmd) => api(`/api/cameras/${cam}/control`, { method: 'POST', body: JSON.stringify(cmd) })
  .catch((e) => toast(e.message));

// ---------- startup ----------
async function boot() {
  info = await api('/api/info').catch(() => ({}));
  authed = info.authed;
  if (info.standalone) for (const o of [...$('#recWhere').options]) if (o.value !== 'phone') o.remove();
  document.title = info.name ? `Sightline · ${info.name}` : 'Sightline';
  await loadCams();
  const fromPath = location.pathname.startsWith('/view/') ? decodeURIComponent(location.pathname.slice(6)) : null;
  select(fromPath || q.get('cam') || cams.find((c) => c.online)?.id || cams[0]?.id || 'default');
  if (q.get('grid') === '1') showGrid(true);
  setInterval(loadCams, 5000);
  renderLock();
  bindUI();
}

async function loadCams() {
  cams = await api('/api/cameras').catch(() => cams);
  const sel = $('#camSel');
  const cur = sel.value;
  sel.innerHTML = '';
  for (const c of cams) sel.add(new Option(`${c.name || c.id}${c.online ? '' : ' (offline)'}`, c.id));
  if (cur) sel.value = cur;
  $('#gridBtn').hidden = !tiles && gridCams().length < 2;
  if (tiles) renderGrid();
  const me = cams.find((c) => c.id === cam);
  if (me) {
    if ((!camState || usesHLS()) && me.state) camState = me.state;
    if (me.caps) camCaps = me.caps;
    recStatus = me.hub_recording;
    renderPill(me.online, me.path);
  }
}

function select(id) {
  cam = id;
  $('#camSel').value = id;
  camState = camCaps = null;
  const c = cams.find((x) => x.id === id);
  if (c) { camState = c.state || null; camCaps = c.caps || null; }
  const muted = player ? player.muted : !(clean && q.get('sound') !== '0');
  player?.close();
  overlay('Connecting…');
  const mode = q.get('mode') || localStorage.getItem('mode') || 'live';
  const delay = +(q.get('delay') || localStorage.getItem('delay') || 2000);
  player = new Player($('#video'), { mode, delayMs: delay, muted, on: onPlayer });
  // Browsers too old for our player (before iOS 16.4) can still play HLS, a few seconds behind.
  const v = $('#hls');
  const hls = !info.standalone && v.canPlayType('application/vnd.apple.mpegurl') && (q.get('player') === 'hls' || !Player.supported());
  v.hidden = !hls;
  $('#video').hidden = !!hls;
  $('#muteBtn').hidden = $('[data-mode]').parentElement.hidden = !!hls; // the video has its own buttons
  if (hls) playHLS(v, id);
  else if (Player.supported()) player.connect(streamURL(id));
  else overlay('This browser cannot play the video. Use a recent Chrome, Edge, Safari or Firefox, or open the RTSP link in VLC.');
  setModeButtons(mode, delay);
  renderControls();
  renderUse();
  loadFiles();
}

function playHLS(v, id) {
  const load = () => { v.src = `/hls/${encodeURIComponent(id)}/index.m3u8`; v.play().catch(() => {}); };
  v.onplaying = () => overlay('');
  v.onerror = () => { overlay('Waiting for the camera…'); setTimeout(() => cam === id && usesHLS() && load(), 3000); };
  load();
}

// ---------- all cameras ----------
function showGrid(on) {
  if (on === !!tiles) return;
  $('#grid').hidden = !on;
  $('#main').hidden = $('#camSel').hidden = $('#pill').hidden = $('#stats').hidden = on;
  $('#gridBtn').textContent = on ? 'One camera' : 'All cameras';
  if (on) {
    player?.close();
    tiles = new Map();
    renderGrid();
  } else {
    for (const t of tiles.values()) t.player.close();
    tiles = null;
    $('#grid').innerHTML = '';
    select(cam);
  }
}

// App-free mode is always listed; it only counts while a phone uses it.
const gridCams = () => cams.filter((c) => c.online || c.platform !== 'scrcpy');

function renderGrid() {
  for (const [id, t] of tiles) if (!gridCams().some((c) => c.id === id)) { t.player.close(); t.el.remove(); tiles.delete(id); }
  for (const c of gridCams()) {
    let t = tiles.get(c.id);
    if (!t) {
      const el = document.createElement('button'), canvas = document.createElement('canvas'), label = document.createElement('span');
      el.append(canvas, label);
      el.onclick = () => { cam = c.id; showGrid(false); };
      $('#grid').append(el);
      t = { el, label, player: new Player(canvas, { muted: true }) };
      if (Player.supported()) t.player.connect(streamURL(c.id));
      tiles.set(c.id, t);
    }
    t.label.textContent = `${c.name || c.id}${c.online ? '' : ' (offline)'}`;
  }
}

function onPlayer(type, m) {
  switch (type) {
    case 'status':
      if (m === 'reconnecting') overlay('Reconnecting…');
      break;
    case 'camera':
      camState = m.camera.state || camState;
      camCaps = m.camera.caps || camCaps;
      renderPill(m.camera.online, m.camera.path);
      if (!m.camera.online) overlay('Camera is offline. Waiting for it to connect…');
      renderControls();
      break;
    case 'playing':
      if (!online) break; // the last picture of an offline camera
      if (soundHint && player.muted && camStreamsAudio()) { soundHint = false; overlay('Click for sound', true); }
      else overlay('');
      break;
    case 'online':
      renderPill(m.online, m.path);
      if (!m.online) overlay('Camera went offline. Waiting…');
      break;
    case 'state':
      camState = m.state;
      renderControls();
      break;
    case 'caps':
      loadCams().then(renderControls);
      break;
    case 'stats':
      recStatus = m.recording;
      renderPill(m.online, m.path);
      $('#stats').textContent = m.online ? `${m.fps} fps · ${(m.kbps / 1000).toFixed(1)} Mbit/s · ${m.viewers} watching${player.mode === 'live' ? ` · ${player.stats.latencyMs} ms ${player.mse ? 'buffer' : 'decode'}` : ''}` : '';
      renderRec();
      break;
    case 'error':
      toast(m);
      break;
  }
}

function camStreamsAudio() { return !!player?.info?.audio; }

function renderPill(on, path) {
  online = on;
  const p = $('#pill');
  p.className = 'pill ' + (!online ? 'off' : path === 'wifi' ? 'wifi' : 'usb');
  p.textContent = !online ? 'offline' : ({ 'usb-aoa': 'USB', 'usb-adb': 'USB (adb)', usbmux: 'USB', wifi: 'Wi-Fi', scrcpy: 'USB (no app)' }[path] || path || 'online');
}

// ---------- UI bindings ----------
function bindUI() {
  $('#camSel').onchange = (e) => select(e.target.value);
  $('#gridBtn').onclick = () => showGrid(!tiles);
  for (const b of document.querySelectorAll('[data-mode]')) {
    b.onclick = () => {
      const delay = +$('#delaySel').value;
      player.setMode(b.dataset.mode, delay);
      localStorage.setItem('mode', b.dataset.mode);
      setModeButtons(b.dataset.mode, delay);
    };
  }
  $('#delaySel').onchange = (e) => {
    localStorage.setItem('delay', e.target.value);
    if (player.mode === 'delay') player.setMode('delay', +e.target.value);
  };
  $('#overlay').onclick = () => { if ($('#overlay').classList.contains('click')) { setMuted(false); } };
  $('#muteBtn').onclick = () => setMuted(!player.muted);
  $('#fsBtn').onclick = () => (document.fullscreenElement ? document.exitFullscreen() : $('#stage').requestFullscreen());
  $('#snapBtn').onclick = snapshot;
  $('#recBtn').onclick = toggleRecord;
  $('#lockBtn').onclick = () => (authed ? logout() : $('#pinDlg').showModal());
  $('#pinCancel').onclick = () => $('#pinDlg').close();
  $('#pinForm').onsubmit = async (e) => {
    e.preventDefault();
    try {
      await api('/api/login', { method: 'POST', body: JSON.stringify({ pin: $('#pinInput').value }) });
      authed = true;
      $('#pinDlg').close();
      $('#pinInput').value = '';
      $('#pinErr').textContent = '';
      renderLock();
    } catch (err) { $('#pinErr').textContent = err.message; }
  };
  for (const t of document.querySelectorAll('[data-tab]')) {
    t.onclick = () => {
      document.querySelectorAll('[data-tab]').forEach((x) => x.classList.toggle('on', x === t));
      document.querySelectorAll('.tab').forEach((x) => (x.hidden = x.id !== t.dataset.tab));
      if (t.dataset.tab === 'filesTab') loadFiles();
      if (t.dataset.tab === 'useTab') loadPhones();
    };
  }
  $('#refreshFiles').onclick = loadFiles;
  document.querySelectorAll('code.copy').forEach((c) => (c.onclick = () => {
    // Plain http:// pages have no clipboard access: select the text instead.
    if (navigator.clipboard) navigator.clipboard.writeText(c.textContent).then(() => toast('Copied'));
    else getSelection().selectAllChildren(c);
  }));
  $('#video').onclick = tapToFocus;
  // Browsers start audio only after a click; OBS needs none.
  if (clean) document.onpointerdown = () => { if (!player.muted) player.setMuted(false); };
}

function setMuted(m) {
  player.setMuted(m);
  $('#muteBtn').textContent = m ? '🔇' : '🔊';
  if ($('#overlay').classList.contains('click')) overlay('');
}

function setModeButtons(mode, delay) {
  document.querySelectorAll('[data-mode]').forEach((b) => b.classList.toggle('on', b.dataset.mode === mode));
  $('#delaySel').value = String(delay);
  $('#delaySel').hidden = mode !== 'delay';
}

function renderLock() {
  $('#lockBtn').textContent = !info.pin_required ? 'Controls open' : authed ? 'Lock controls' : 'Unlock controls';
  $('#lockBtn').disabled = !info.pin_required;
  $('#lockedNote').hidden = authed;
  loadPhones();
  renderControls();
}

async function logout() {
  await api('/api/logout', { method: 'POST' }).catch(() => {});
  authed = false;
  renderLock();
}

// ---------- camera controls ----------
function activeCam() {
  const list = camCaps?.cameras || [];
  return list.find((c) => c.id === camState?.camera_id) || list[0];
}

function renderControls() {
  const box = $('#controls');
  if (box.querySelector('input:active')) return; // do not pull a slider out of the user's hand
  box.innerHTML = '';
  if (!camCaps || !camState) {
    box.innerHTML = '<p class="note">Waiting for the camera to report its settings…</p>';
    return;
  }
  const dis = !authed;
  const c = activeCam() || {};
  const add = (label, el, val) => {
    const row = document.createElement('div');
    row.className = 'ctl';
    const l = document.createElement('label');
    l.textContent = label;
    const v = document.createElement('span');
    v.className = 'val';
    v.textContent = val ?? '';
    row.append(l, el, v);
    box.append(row);
    return v;
  };
  const sel = (opts, value, on) => {
    const s = document.createElement('select');
    for (const [v, t] of opts) s.add(new Option(t, v));
    s.value = String(value);
    s.disabled = dis;
    s.onchange = () => on(s.value);
    return s;
  };
  const range = (min, max, step, value, fmt, on) => {
    const r = document.createElement('input');
    Object.assign(r, { type: 'range', min, max, step, value });
    r.disabled = dis;
    r.onchange = () => on(+r.value);
    return [r, fmt(+value)];
  };
  const toggle = (value, on) => {
    const b = document.createElement('button');
    b.textContent = value ? 'On' : 'Off';
    b.classList.toggle('on', !!value);
    b.disabled = dis;
    b.onclick = () => on(!value);
    return b;
  };
  const set = (patch) => control({ cmd: 'set', ...patch });
  const slider = (label, min, max, step, value, fmt, key) => {
    const [r, txt] = range(min, max, step, value, fmt, (x) => set(key(x)));
    const v = add(label, r, txt);
    r.oninput = () => (v.textContent = fmt(+r.value));
  };

  const cameras = camCaps.cameras || [];
  if (cameras.length > 1) {
    add('Lens', sel(cameras.map((x) => [x.id, `${x.name || x.facing} (${x.id})`]), camState.camera_id, (v) => set({ camera_id: v })));
  }
  if (c.sizes?.length) add('Resolution', sel(c.sizes.map((s) => [s, s]), camState.size, (v) => set({ size: v })));
  if (c.fps?.length) add('Frame rate', sel(c.fps.map((f) => [f, `${f} fps`]), camState.fps, (v) => set({ fps: +v })));
  if (camCaps.codecs?.length > 1) add('Codec', sel(camCaps.codecs.map((x) => [x, x.toUpperCase()]), camState.codec, (v) => set({ codec: v })));
  if (camState.bitrate) {
    const max = (camCaps.max_bitrate || 50e6) / 1e6;
    slider('Bitrate', 1, max, 1, Math.round(camState.bitrate / 1e6), (x) => `${x} Mb`, (x) => ({ bitrate: x * 1e6 }));
  }
  if (c.zoom && c.zoom[1] > c.zoom[0]) {
    slider('Zoom', c.zoom[0], c.zoom[1], 0.1, camState.zoom ?? 1, (x) => `${x.toFixed(1)}×`, (x) => ({ zoom: x }));
  }
  if (c.torch) add('Torch', toggle(camState.torch, (v) => set({ torch: v })));
  if (c.focus_modes?.length) {
    const f = camState.focus || {};
    add('Focus', sel(c.focus_modes.map((m) => [m, { continuous: 'Continuous', auto: 'Tap to focus', locked: 'Locked', manual: 'Manual' }[m] || m]),
      f.mode || 'continuous', (v) => set({ focus: { mode: v } })));
    if (f.mode === 'manual' && c.min_focus_distance > 0) {
      slider('Distance', 0, c.min_focus_distance, 0.01, f.distance ?? 0, (x) => (!x ? '∞' : c.focus_metric === false ? `${Math.round(x * 100)}% near` : `${(1 / x).toFixed(2)} m`), (x) => ({ focus: { mode: 'manual', distance: x } }));
    }
  }
  if (c.ev) {
    const e = camState.exposure || {};
    slider('Exposure', c.ev[0], c.ev[1], c.ev_step || 0.1, e.ev ?? 0, (x) => `${x > 0 ? '+' : ''}${x.toFixed(1)} EV`, (x) => ({ exposure: { ev: x } }));
    add('AE lock', toggle(e.lock, (v) => set({ exposure: { lock: v } })));
  }
  if (c.awb_lock) add('WB lock', toggle(camState.awb_lock, (v) => set({ awb_lock: v })));
  if (c.stabilization?.length > 1) add('Stabilize', sel(c.stabilization.map((m) => [m, m]), camState.stabilization || 'off', (v) => set({ stabilization: v })));
  if (camCaps.audio) add('Microphone', toggle(camState.mic, (v) => set({ mic: v })));
  if (camState.battery != null) {
    const row = document.createElement('p');
    row.className = 'note';
    row.textContent = `Phone battery ${camState.battery}%${camState.charging ? ' (charging)' : ''}${camState.temperature ? ` · ${camState.temperature.toFixed(0)} °C` : ''}`;
    box.append(row);
  }
  for (const text of [
    camState.hot && 'The phone is hot. Lower the frame rate or resolution, or move it out of the sun.',
    camState.uploads > 0 && `${camState.uploads} file${camState.uploads > 1 ? 's' : ''} still copying from the phone.`,
  ]) {
    if (!text) continue;
    const row = document.createElement('p');
    row.className = 'note';
    row.textContent = text;
    box.append(row);
  }
  const k = document.createElement('div');
  k.className = 'row';
  const kb = document.createElement('button');
  kb.className = 'ghost';
  kb.textContent = 'Request keyframe';
  kb.disabled = dis;
  kb.onclick = () => control({ cmd: 'keyframe' });
  k.append(kb);
  box.append(k);

  const canPhone = camCaps.record !== false;
  for (const o of $('#recWhere').options) if (o.value !== 'hub') o.disabled = !canPhone;
  if (!canPhone && !info.standalone) $('#recWhere').value = 'hub';
  renderRec();
}

function tapToFocus(e) {
  const c = activeCam();
  if (!authed || !c?.focus_modes?.includes('auto') || clean) return;
  const r = e.target.getBoundingClientRect();
  // Account for letterboxing (object-fit: contain).
  const vw = e.target.width, vh = e.target.height;
  const s = Math.min(r.width / vw, r.height / vh);
  const ox = (r.width - vw * s) / 2, oy = (r.height - vh * s) / 2;
  const x = (e.clientX - r.left - ox) / (vw * s), y = (e.clientY - r.top - oy) / (vh * s);
  if (x < 0 || x > 1 || y < 0 || y > 1) return;
  const ring = $('#focusRing');
  ring.style.left = `${e.clientX - $('#stage').getBoundingClientRect().left}px`;
  ring.style.top = `${e.clientY - $('#stage').getBoundingClientRect().top}px`;
  ring.hidden = false;
  setTimeout(() => (ring.hidden = true), 900);
  control({ cmd: 'set', focus: { mode: 'auto', point: [+x.toFixed(3), +y.toFixed(3)] } });
}

// ---------- recording & snapshots ----------
function phoneRecording() { return camState?.recording?.state === 'recording'; }

function renderRec() {
  const hub = recStatus?.recording, phone = phoneRecording();
  const btn = $('#recBtn');
  btn.classList.toggle('recording', hub || phone);
  btn.textContent = hub || phone ? '■ Stop' : '● Rec';
  btn.disabled = !authed;
  const since = hub ? new Date(recStatus.since) : phone && camState.recording.since ? new Date(camState.recording.since) : null;
  $('#recTime').textContent = since ? fmtDur((Date.now() - since) / 1000) + (hub && phone ? ' (both)' : hub ? ' (homelab)' : ' (phone)') + (phone && camState.recording.bytes ? ` ${(camState.recording.bytes / 1e6).toFixed(0)} MB` : '') : '';
  $('#recQuality').hidden = $('#recWhere').value === 'hub';
  $('#recWhere').disabled = $('#recQuality').disabled = !authed || hub || phone;
}
setInterval(renderRec, 1000);

function fmtDur(s) {
  s = Math.max(0, Math.floor(s));
  const h = Math.floor(s / 3600), m = Math.floor((s % 3600) / 60);
  return `${h ? h + ':' : ''}${String(m).padStart(h ? 2 : 1, '0')}:${String(s % 60).padStart(2, '0')}`;
}

async function toggleRecord() {
  const hub = recStatus?.recording, phone = phoneRecording();
  try {
    if (hub || phone) {
      const where = hub && phone ? 'both' : hub ? 'hub' : 'phone';
      await api(`/api/cameras/${cam}/record`, { method: 'POST', body: JSON.stringify({ action: 'stop', where }) });
      toast(where === 'hub' ? 'Saved on the homelab' : info.standalone ? 'Saved on the phone' : 'Stopped. The phone file will copy to the homelab.');
    } else {
      const where = $('#recWhere').value;
      await api(`/api/cameras/${cam}/record`, { method: 'POST', body: JSON.stringify({ action: 'start', where, quality: $('#recQuality').value }) });
      toast('Recording');
    }
    setTimeout(loadCams, 300);
  } catch (e) { toast(e.message); }
}

async function snapshot() {
  if (usesHLS()) player._paint($('#hls'), $('#hls').videoWidth, $('#hls').videoHeight);
  const blob = await player.snapshot();
  if (blob) {
    const a = document.createElement('a');
    a.href = URL.createObjectURL(blob);
    a.download = `sightline-${new Date().toISOString().replace(/[:.]/g, '-')}.png`;
    a.click();
    setTimeout(() => URL.revokeObjectURL(a.href), 5000);
  }
  if (!authed) return;
  if (camCaps?.snapshot) {
    control({ cmd: 'snapshot', upload: true }).then(() => toast('Full-resolution photo taken on the phone'));
  } else if (blob) {
    fetch(`/api/cameras/${cam}/snapshot`, { method: 'POST', headers: { 'Content-Type': 'image/png' }, body: blob })
      .then(() => toast('Snapshot saved on the homelab'));
  }
}

async function loadFiles() {
  const ul = $('#files');
  const files = await api('/api/recordings').catch(() => []);
  ul.innerHTML = files.length ? '' : '<li class="note">No recordings yet.</li>';
  for (const f of files) {
    const li = document.createElement('li');
    const name = document.createElement('a');
    name.href = `/files/${f.path}`;
    name.target = '_blank';
    name.textContent = f.name;
    const acts = document.createElement('span');
    acts.className = 'acts';
    const dl = document.createElement('a');
    dl.href = `/files/${f.path}?download=1`;
    dl.textContent = '⬇';
    dl.title = 'Download';
    acts.append(dl);
    if (authed) {
      const del = document.createElement('button');
      del.className = 'ghost';
      del.textContent = '✕';
      del.title = 'Delete';
      del.onclick = async () => {
        if (!confirm(`Delete ${f.name}?`)) return;
        await api(`/api/recordings/${f.path}`, { method: 'DELETE' }).catch((e) => toast(e.message));
        loadFiles();
      };
      acts.append(del);
    }
    const meta = document.createElement('span');
    meta.className = 'meta';
    meta.textContent = `${f.camera} · ${f.source} · ${(f.size / 1e6).toFixed(1)} MB · ${new Date(f.time).toLocaleString()}`;
    li.append(name, acts, meta);
    ul.append(li);
  }
}

async function loadPhones() {
  $('#phonesBox').hidden = !authed;
  if (!authed) return;
  if (info.standalone) return void ($('#phonesBox').hidden = true);
  const phones = await api('/api/pairings').catch(() => []);
  const ul = $('#phones');
  ul.innerHTML = phones.length ? '' : '<li class="note">None yet.</li>';
  for (const p of phones) {
    const li = document.createElement('li');
    const name = document.createElement('span');
    name.textContent = p.name || p.id;
    const acts = document.createElement('span');
    acts.className = 'acts';
    const del = document.createElement('button');
    del.className = 'ghost';
    del.textContent = 'Remove';
    del.onclick = async () => {
      if (!confirm(`Remove ${name.textContent}? It will need the PIN to connect over Wi-Fi again.`)) return;
      await api(`/api/pairings/${p.id}`, { method: 'DELETE' }).catch((e) => toast(e.message));
      loadPhones();
    };
    acts.append(del);
    const meta = document.createElement('span');
    meta.className = 'meta';
    meta.textContent = `Paired ${new Date(p.paired).toLocaleString()}`;
    li.append(name, acts, meta);
    ul.append(li);
  }
}

function renderUse() {
  const base = `${location.origin}/view/${encodeURIComponent(cam)}?clean=1`;
  $('#obsLive').textContent = `${base}&mode=live`;
  $('#obsDelay').textContent = `${base}&mode=delay&delay=2000`;
  $('#rtspUrl').textContent = info.rtsp_port ? `rtsp://${location.hostname}:${info.rtsp_port}/cam/${cam}` : 'RTSP is turned off';
  $('#hlsBox').hidden = !!info.standalone;
  $('#hlsUrl').textContent = `${location.origin}/hls/${encodeURIComponent(cam)}/index.m3u8`;
  $('#pairNote').textContent = info.standalone ? 'This page comes straight from the phone, without a homelab.' : info.pin_required
    ? `In the Sightline app, add this homelab (${location.hostname}) and enter the same PIN you use here. Over USB no PIN is needed.`
    : `In the Sightline app, add this homelab (${location.hostname}).`;
}

boot();
