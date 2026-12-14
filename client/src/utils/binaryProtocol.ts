import { DATA_HEADER_SIZE, RELAY_PROTOCOL_VERSION } from '../types';

export interface DataFrameHeader {
  version: number;
  type: number;
  flags: number;
  reserved: number;
  transferId: string;
  chunkIndex: number;
  totalChunks: number;
  payloadLength: number;
  crc32: number;
}

function uuidToBytes(id: string): Uint8Array {
  const hex = id.replace(/-/g, '');
  if (hex.length !== 32 || !/^[0-9a-f]+$/i.test(hex)) {
    throw new Error('invalid transfer id');
  }
  const out = new Uint8Array(16);
  for (let i = 0; i < 16; i++) {
    out[i] = parseInt(hex.slice(i * 2, i * 2 + 2), 16);
  }
  return out;
}

function bytesToUuid(bytes: Uint8Array): string {
  const hex: string[] = [];
  for (const b of bytes) hex.push(b.toString(16).padStart(2, '0'));
  const s = hex.join('');
  return `${s.slice(0, 8)}-${s.slice(8, 12)}-${s.slice(12, 16)}-${s.slice(16, 20)}-${s.slice(20)}`;
}

export function encodeDataFrame(
  header: Omit<DataFrameHeader, 'version' | 'type' | 'payloadLength' | 'reserved'>,
  payload: Uint8Array,
): ArrayBuffer {
  const out = new Uint8Array(DATA_HEADER_SIZE + payload.byteLength);
  const view = new DataView(out.buffer);
  out[0] = RELAY_PROTOCOL_VERSION;
  out[1] = 1; // frame type: data
  out[2] = header.flags & 0xff;
  out[3] = 0;

  out.set(uuidToBytes(header.transferId), 4);
  view.setUint32(20, header.chunkIndex, false);
  view.setUint32(24, header.totalChunks, false);
  view.setUint32(28, payload.byteLength, false);
  view.setUint32(32, header.crc32, false);
  out.set(payload, DATA_HEADER_SIZE);
  return out.buffer;
}

export function parseDataFrame(data: ArrayBuffer): { header: DataFrameHeader; payload: Uint8Array } {
  if (data.byteLength < DATA_HEADER_SIZE) {
    throw new Error('data frame shorter than header');
  }
  const bytes = new Uint8Array(data);
  const view = new DataView(data);
  const version = bytes[0];
  const type = bytes[1];
  if (version !== RELAY_PROTOCOL_VERSION) throw new Error(`unsupported frame version ${version}`);
  if (type !== 1) throw new Error(`unsupported frame type ${type}`);

  const payloadLength = view.getUint32(28, false);
  if (payloadLength !== data.byteLength - DATA_HEADER_SIZE) {
    throw new Error('payload length mismatch');
  }
  const header: DataFrameHeader = {
    version,
    type,
    flags: bytes[2],
    reserved: bytes[3],
    transferId: bytesToUuid(bytes.subarray(4, 20)),
    chunkIndex: view.getUint32(20, false),
    totalChunks: view.getUint32(24, false),
    payloadLength,
    crc32: view.getUint32(32, false),
  };
  if (header.totalChunks > 0 && header.chunkIndex >= header.totalChunks) {
    throw new Error('chunk index out of range');
  }
  return { header, payload: bytes.subarray(DATA_HEADER_SIZE) };
}

const CRC_TABLE = (() => {
  const table = new Uint32Array(256);
  for (let n = 0; n < 256; n++) {
    let c = n;
    for (let k = 0; k < 8; k++) {
      c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1;
    }
    table[n] = c >>> 0;
  }
  return table;
})();

export function crc32(data: Uint8Array): number {
  let crc = 0xffffffff;
  for (let i = 0; i < data.length; i++) {
    crc = CRC_TABLE[(crc ^ data[i]) & 0xff] ^ (crc >>> 8);
  }
  return (crc ^ 0xffffffff) >>> 0;
}

/** Decode the relay's little-endian uint64 bitmap. */
export function decodeBitmap(have: string, totalChunks: number): Uint8Array {
  const binary = atob(have);
  const expected = Math.ceil(totalChunks / 64) * 8;
  if (binary.length !== expected) {
    throw new Error('bitmap size does not match totalChunks');
  }
  const out = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i++) out[i] = binary.charCodeAt(i);
  return out;
}

export function bitmapHas(bitmap: Uint8Array, index: number): boolean {
  const byte = index >>> 3;
  return byte < bitmap.length && (bitmap[byte] & (1 << (index & 7))) !== 0;
}

export function firstMissingChunk(have: string, totalChunks: number): number {
  const bitmap = decodeBitmap(have, totalChunks);
  for (let i = 0; i < totalChunks; i++) {
    if (!bitmapHas(bitmap, i)) return i;
  }
  return totalChunks;
}
