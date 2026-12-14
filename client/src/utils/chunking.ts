import type { FileChunkMessage } from '../types';
import { CHUNK_SIZE } from '../types';

export function generateId(): string {
  // crypto.randomUUID() is only exposed in secure contexts (HTTPS/localhost).
  // The relay protocol requires a 16-byte UUID, so fall back to manual v4
  // generation instead of a non-UUID base36 string.
  if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') {
    return crypto.randomUUID();
  }

  const bytes = new Uint8Array(16);
  if (typeof crypto !== 'undefined' && typeof crypto.getRandomValues === 'function') {
    crypto.getRandomValues(bytes);
  } else {
    for (let i = 0; i < bytes.length; i++) {
      bytes[i] = Math.floor(Math.random() * 256);
    }
  }
  // RFC 4122 version 4 and variant bits.
  bytes[6] = (bytes[6] & 0x0f) | 0x40;
  bytes[8] = (bytes[8] & 0x3f) | 0x80;

  const hex = Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('');
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
}

export function sanitizeFileName(name: string): string {
  return name.replace(/[:<>"/\\|?*]/g, '_');
}

function arrayBufferToBase64(buffer: ArrayBuffer): string {
  const bytes = new Uint8Array(buffer);
  let binary = '';
  for (let i = 0; i < bytes.length; i++) {
    binary += String.fromCharCode(bytes[i]);
  }
  return btoa(binary);
}

function base64ToArrayBuffer(base64: string): Uint8Array {
  const binary = atob(base64);
  const bytes = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i++) {
    bytes[i] = binary.charCodeAt(i);
  }
  return bytes;
}

export async function* chunkFileStream(
  file: File,
  transferId: string,
  chunkSize: number = CHUNK_SIZE,
): AsyncGenerator<FileChunkMessage> {
  const totalChunks = Math.ceil(file.size / chunkSize);

  for (let i = 0; i < totalChunks; i++) {
    const start = i * chunkSize;
    const end = Math.min(start + chunkSize, file.size);
    const buffer = await file.slice(start, end).arrayBuffer();
    yield {
      type: 'FILE_CHUNK',
      transferId,
      chunkIndex: i,
      totalChunks,
      fileName: file.name,
      fileType: file.type,
      chunkData: arrayBufferToBase64(buffer),
    };
  }
}


export function reassembleFile(
  chunks: Map<number, string>,
  fileType: string,
): Blob {
  const chunksList: { index: number; data: string }[] = [];
  chunks.forEach((data, index) => chunksList.push({ index, data }));
  chunksList.sort((a, b) => a.index - b.index);

  const totalSize = chunksList.reduce(
    (sum, c) => sum + atob(c.data).length,
    0,
  );
  const result = new Uint8Array(totalSize);
  let offset = 0;

  for (const { data } of chunksList) {
    const bytes = base64ToArrayBuffer(data);
    result.set(bytes, offset);
    offset += bytes.length;
  }

  return new Blob([result], { type: fileType });
}
