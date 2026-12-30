// Saves 2 seconds of a stream as the MP4 the web UI's MSE fallback would play:
//   node mse-dump.mjs ws://hub:7702/ws/stream/default out   -> out-video.mp4, out-audio.mp4
import { writeFileSync } from 'node:fs';
import { muxers } from '../internal/web/ui/mse.js';

const [url, prefix] = process.argv.slice(2);
const ws = new WebSocket(url);
ws.binaryType = 'arraybuffer';
let mux, base;
const out = [[], []];
ws.onerror = () => { console.error('cannot connect to', url); process.exit(1); };
ws.onmessage = ({ data }) => {
  if (typeof data === 'string') {
    const m = JSON.parse(data);
    if (m.type !== 'init') return;
    mux = muxers(m);
    mux.forEach((x, i) => { out[i] = x ? [Buffer.from(x.info.mp4, 'base64')] : []; });
    return;
  }
  const dv = new DataView(data), track = dv.getUint8(0), pts = Number(dv.getBigInt64(2));
  base ??= pts;
  if (pts < base) return;
  const f = mux[track]?.push(pts - base, dv.getUint8(1) === 1 || track === 1, new Uint8Array(data, 10));
  if (f) out[track].push(f);
};
setTimeout(() => {
  ['video', 'audio'].forEach((n, i) => writeFileSync(`${prefix}-${n}.mp4`, Buffer.concat(out[i])));
  process.exit(0);
}, 2000);
