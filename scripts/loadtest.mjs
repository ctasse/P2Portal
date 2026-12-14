#!/usr/bin/env node
/**
 * Dependency-free relay load smoke test (Node 22+ has global WebSocket/fetch).
 *
 *   RELAY_HTTP=http://127.0.0.1:8080 RELAY_WS=ws://127.0.0.1:8080 \
 *   ROOMS=25 CONCURRENCY=5 node scripts/loadtest.mjs
 *
 * Each virtual room joins a sender and a receiver, relays one small binary
 * frame, waits for the final ACK, then disconnects. It reports latency
 * percentiles and throughput; point Prometheus/Grafana at the same run for
 * dashboards.
 */

const httpBase = (process.env.RELAY_HTTP || 'http://127.0.0.1:8080').replace(/\/+$/, '');
const wsBase = (process.env.RELAY_WS || 'ws://127.0.0.1:8080').replace(/\/+$/, '').replace(/\/ws$/i, '');
const totalRooms = Number(process.env.ROOMS || 25);
const concurrency = Number(process.env.CONCURRENCY || 5);

function connect(url) {
  return new Promise((resolve, reject) => {
    const ws = new WebSocket(url);
    ws.binaryType = 'arraybuffer';
    const queue = [];
    const waiters = [];
    let settled = false;
    ws.onmessage = (event) => {
      let value = event.data;
      if (typeof value === 'string') {
        try { value = JSON.parse(value); } catch { return; }
      }
      if (waiters.length) waiters.shift()(value);
      else queue.push(value);
    };
    ws.onerror = () => {
      if (settled) return;
      settled = true;
      reject(new Error(`websocket error: ${url}`));
    };
    ws.onclose = (event) => {
      if (settled || event.code === 1000) return;
      settled = true;
      reject(new Error(`closed ${event.code} ${event.reason}`));
    };
    ws.onopen = () => {
      settled = true;
      resolve({
        ws,
        next: (timeout = 15000) => new Promise((res, rej) => {
          if (queue.length) return res(queue.shift());
          const timer = setTimeout(() => rej(new Error('message timeout')), timeout);
          waiters.push((v) => { clearTimeout(timer); res(v); });
        }),
        send: (v) => ws.send(JSON.stringify(v)),
        sendBinary: (v) => ws.send(v),
        close: () => ws.close(1000),
      });
    };
  });
}

async function waitType(client, type) {
  for (;;) {
    const msg = await client.next();
    if (msg && msg.type === type) return msg;
  }
}

function frame(transferId, index, total, payload) {
  const out = new Uint8Array(36 + payload.byteLength);
  const view = new DataView(out.buffer);
  out[0] = 2; out[1] = 1;
  const hex = transferId.replace(/-/g, '');
  for (let i = 0; i < 16; i++) out[4 + i] = parseInt(hex.slice(i * 2, i * 2 + 2), 16);
  view.setUint32(20, index);
  view.setUint32(24, total);
  view.setUint32(28, payload.byteLength);
  out.set(payload, 36);
  return out.buffer;
}

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

async function admission(url, options) {
  for (let attempt = 0; attempt < 8; attempt++) {
    try {
      const res = await fetch(url, options);
      if (res.status !== 429 && res.status !== 503) return res;
      if (attempt === 7) return res;
    } catch (err) {
      if (attempt === 7) throw err;
    }
    await sleep(Math.min(300 * 2 ** attempt, 3000));
  }
  throw new Error('admission retries exhausted');
}

async function connectWithRetry(url) {
  let lastError;
  for (let attempt = 0; attempt < 8; attempt++) {
    try {
      return await connect(url);
    } catch (err) {
      lastError = err;
      await sleep(Math.min(300 * 2 ** attempt, 3000));
    }
  }
  throw lastError;
}

async function oneRoom() {
  const started = performance.now();
  const roomRes = await admission(`${httpBase}/api/v1/rooms`, { method: 'POST' });
  if (!roomRes.ok) throw new Error(`create room ${roomRes.status}`);
  const room = await roomRes.json();
  const ticketRes = await admission(`${httpBase}/api/v1/rooms/${room.roomCode}/tickets`, {
    method: 'POST',
    headers: { 'content-type': 'application/json' },
    body: JSON.stringify({ role: 'receiver' }),
  });
  if (!ticketRes.ok) throw new Error(`claim ticket ${ticketRes.status}`);
  const receiverTicket = await ticketRes.json();

  const qs = (role, ticket) =>
    `${wsBase}/ws?room=${room.roomCode}&role=${role}&protocol=2&ticket=${encodeURIComponent(ticket)}`;
  let sender;
  let receiver;
  try {
    sender = await connectWithRetry(qs('sender', room.ticket));
    await waitType(sender, 'ROOM_JOINED');
    receiver = await connectWithRetry(qs('receiver', receiverTicket.ticket));
    await waitType(receiver, 'ROOM_JOINED');
    await waitType(receiver, 'PEER_JOINED');
    await waitType(sender, 'PEER_JOINED');

    const transferId = crypto.randomUUID();
    const payload = new Uint8Array(1024);
    sender.send({
      type: 'FILE_INFO', transferId, fileName: 'load.bin',
      fileType: 'application/octet-stream', fileSize: payload.byteLength, totalChunks: 1,
    });
    await waitType(receiver, 'FILE_INFO');
    sender.sendBinary(frame(transferId, 0, 1, payload));
    const binary = await receiver.next();
    if (!(binary instanceof ArrayBuffer) || binary.byteLength !== 36 + payload.byteLength) {
      throw new Error('unexpected binary frame');
    }
    receiver.send({ type: 'FILE_ACK', transferId, chunkIndex: 0, totalChunks: 1 });
    await waitType(sender, 'FILE_ACK');
    return performance.now() - started;
  } finally {
    sender?.close();
    receiver?.close();
  }
}

const durations = [];
let next = 0;
let failed = 0;

async function worker() {
  for (;;) {
    const index = next++;
    if (index >= totalRooms) return;
    try {
      durations.push(await oneRoom());
    } catch (err) {
      failed += 1;
      console.error(`room ${index} failed:`, err.message);
    }
  }
}

const started = performance.now();
await Promise.all(Array.from({ length: concurrency }, () => worker()));
const elapsed = performance.now() - started;
durations.sort((a, b) => a - b);
const percentile = (p) => durations[Math.min(durations.length - 1, Math.floor(durations.length * p))] ?? 0;
console.log(JSON.stringify({
  rooms: totalRooms,
  completed: durations.length,
  failed,
  elapsedMs: Math.round(elapsed),
  throughputRoomsPerSec: Number((durations.length / (elapsed / 1000)).toFixed(1)),
  p50Ms: Math.round(percentile(0.5)),
  p95Ms: Math.round(percentile(0.95)),
}, null, 2));
process.exit(failed > 0 ? 1 : 0);
