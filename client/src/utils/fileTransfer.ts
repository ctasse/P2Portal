import type {
  AppAction,
  ChunkMessage,
  FileAckMessage,
  FileChunkMessage,
  FileInfoMessage,
  ResumeStateMessage,
} from '../types';
import { CHUNK_SIZE, RELAY_CHUNK_SIZE } from '../types';
import {
  crc32,
  encodeDataFrame,
  firstMissingChunk,
  parseDataFrame,
} from './binaryProtocol';

interface P2PDownload {
  transferId: string;
  fileType: string;
  buffer: Uint8Array<ArrayBuffer>;
  received: Set<number>;
  totalChunks: number;
  writtenEnd: number;
}

const p2pDownloads = new Map<string, P2PDownload>();

function base64ToBytes(base64: string): Uint8Array {
  const binary = atob(base64);
  const out = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i++) out[i] = binary.charCodeAt(i);
  return out;
}

interface RelayDownload {
  transferId: string;
  token?: string;
  fileName: string;
  fileType: string;
  fileSize: number;
  totalChunks: number;
  buffer: Uint8Array<ArrayBuffer>;
  received: Set<number>;
  lastAcked: number;
  ackTimer: ReturnType<typeof setTimeout> | null;
  remotePeerId: string;
}

interface RelayUpload {
  transferId: string;
  file: File;
  totalChunks: number;
  nextChunk: number;
  restartFrom: number | null;
  ackedThrough: number;
  completed: boolean;
  failed: boolean;
  error: string | null;
}

export interface RelayUploadIO {
  sendMessage: (message: unknown) => boolean | void;
  sendBinary: (data: ArrayBuffer) => boolean;
  waitForOpen: (timeoutMs?: number) => Promise<boolean>;
  bufferedAmount: () => number;
}

const downloads = new Map<string, RelayDownload>();
const uploads = new Map<string, RelayUpload>();

const sleep = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms));

export function handleIncomingMessage(
  data: unknown,
  remotePeerId: string,
  dispatch: React.Dispatch<AppAction>,
): void {
  const msg = data as ChunkMessage & { type?: string };
  if (!msg || !msg.type) return;

  switch (msg.type) {
    case 'FILE_INFO':
      handleFileInfo(msg as FileInfoMessage, remotePeerId, dispatch);
      break;
    case 'FILE_CHUNK':
      handleFileChunk(msg as FileChunkMessage, remotePeerId, dispatch);
      break;
    case 'FILE_ACK':
      handleFileAck(msg as FileAckMessage, dispatch);
      break;
    case 'FILE_ERROR': {
      const errorMsg = msg as unknown as {
        transferId: string;
        chunkIndex?: number;
        error?: string;
      };
      if (!errorMsg.transferId) break;
      const upload = uploads.get(errorMsg.transferId);
      if (upload && typeof errorMsg.chunkIndex === 'number') {
        // A corrupt frame: resend just this chunk instead of failing the
        // whole transfer. The ACK bitmap remains the source of truth.
        upload.restartFrom =
          upload.restartFrom === null
            ? errorMsg.chunkIndex
            : Math.min(upload.restartFrom, errorMsg.chunkIndex);
        break;
      }
      const error = errorMsg.error ?? '传输失败';
      markUploadFailed(errorMsg.transferId, error);
      dispatch({
        type: 'TRANSFER_ERROR',
        payload: { transferId: errorMsg.transferId, error },
      });
      break;
    }
    case 'RESUME_STATE':
      handleResumeState(msg as ResumeStateMessage, dispatch);
      break;
    case 'TRANSFER_LIMIT_EXCEEDED': {
      const id = (msg as { transferId?: string }).transferId ?? '';
      if (id) {
        failTransfer(id, '传输超过中继服务器大小限制', dispatch);
      }
      break;
    }
    case 'RESUME_REQUEST':
    case 'ERROR':
      break;
  }
}

function handleFileInfo(
  msg: FileInfoMessage,
  remotePeerId: string,
  dispatch: React.Dispatch<AppAction>,
): void {
  dispatch({
    type: 'TRANSFER_INIT',
    payload: {
      transferId: msg.transferId,
      direction: 'download',
      fileName: msg.fileName,
      fileType: msg.fileType,
      fileSize: msg.fileSize,
      totalChunks: msg.totalChunks,
      receivedChunks: 0,
      status: 'pending',
      error: null,
      remotePeerId,
    },
  });

  if (msg.protocolVersion === 2) {
    const existing = downloads.get(msg.transferId);
    if (existing?.ackTimer) clearTimeout(existing.ackTimer);
    downloads.set(msg.transferId, {
      transferId: msg.transferId,
      token: msg.token,
      fileName: msg.fileName,
      fileType: msg.fileType,
      fileSize: msg.fileSize,
      totalChunks: msg.totalChunks,
      buffer: new Uint8Array(msg.fileSize),
      received: new Set(),
      lastAcked: -1,
      ackTimer: null,
      remotePeerId,
    });
  } else {
    p2pDownloads.set(msg.transferId, {
      transferId: msg.transferId,
      fileType: msg.fileType,
      buffer: new Uint8Array(msg.totalChunks * CHUNK_SIZE),
      received: new Set(),
      totalChunks: msg.totalChunks,
      writtenEnd: 0,
    });
  }
}

function handleFileChunk(
  msg: FileChunkMessage,
  remotePeerId: string,
  dispatch: React.Dispatch<AppAction>,
): void {
  let download = p2pDownloads.get(msg.transferId);
  if (!download) {
    download = {
      transferId: msg.transferId,
      fileType: msg.fileType,
      buffer: new Uint8Array(msg.totalChunks * CHUNK_SIZE),
      received: new Set(),
      totalChunks: msg.totalChunks,
      writtenEnd: 0,
    };
    p2pDownloads.set(msg.transferId, download);
    dispatch({
      type: 'TRANSFER_INIT',
      payload: {
        transferId: msg.transferId,
        direction: 'download',
        fileName: msg.fileName,
        fileType: msg.fileType,
        fileSize: download.buffer.byteLength,
        totalChunks: msg.totalChunks,
        receivedChunks: 0,
        status: 'transferring',
        error: null,
        remotePeerId,
      },
    });
  }

  try {
    const bytes = base64ToBytes(msg.chunkData);
    const offset = msg.chunkIndex * CHUNK_SIZE;
    if (offset + bytes.byteLength > download.buffer.byteLength) {
      throw new Error('chunk exceeds declared file size');
    }
    download.buffer.set(bytes, offset);
    download.received.add(msg.chunkIndex);
    download.writtenEnd = Math.max(download.writtenEnd, offset + bytes.byteLength);
  } catch (err) {
    p2pDownloads.delete(msg.transferId);
    dispatch({
      type: 'TRANSFER_ERROR',
      payload: {
        transferId: msg.transferId,
        error: err instanceof Error ? err.message : 'Invalid file chunk',
      },
    });
    return;
  }

  dispatch({
    type: 'TRANSFER_PROGRESS',
    payload: { transferId: msg.transferId, receivedChunks: download.received.size },
  });

  if (download.received.size === download.totalChunks) {
    try {
      const blob = new Blob([download.buffer.subarray(0, download.writtenEnd)], {
        type: download.fileType,
      });
      const objectUrl = URL.createObjectURL(blob);
      dispatch({
        type: 'TRANSFER_COMPLETE',
        payload: { transferId: msg.transferId, fileBlob: blob, objectUrl },
      });
    } catch (err) {
      dispatch({
        type: 'TRANSFER_ERROR',
        payload: {
          transferId: msg.transferId,
          error: err instanceof Error ? err.message : 'Failed to reassemble file',
        },
      });
    } finally {
      p2pDownloads.delete(msg.transferId);
    }
  }
}

/** Handle a protocol-v2 binary frame received from the relay. */
export function handleRelayBinary(
  data: ArrayBuffer,
  dispatch: React.Dispatch<AppAction>,
  sendMessage: (message: unknown) => void,
): void {
  let header;
  let payload: Uint8Array;
  try {
    const parsed = parseDataFrame(data);
    header = parsed.header;
    payload = parsed.payload;
  } catch {
    return;
  }

  const download = downloads.get(header.transferId);
  if (!download) return;
  if (crc32(payload) !== header.crc32) {
    sendMessage({
      type: 'FILE_ERROR',
      transferId: header.transferId,
      chunkIndex: header.chunkIndex,
      error: 'CRC mismatch',
    });
    return;
  }
  if (header.chunkIndex >= download.totalChunks) return;

  const offset = header.chunkIndex * RELAY_CHUNK_SIZE;
  if (offset + payload.byteLength > download.buffer.byteLength) {
    return;
  }
  download.buffer.set(payload, offset);
  download.received.add(header.chunkIndex);
  dispatch({
    type: 'TRANSFER_PROGRESS',
    payload: {
      transferId: download.transferId,
      receivedChunks: download.received.size,
    },
  });

  scheduleAck(download, sendMessage);
  if (download.received.size >= download.totalChunks) {
    flushAck(download, sendMessage);
    completeDownload(download, dispatch);
  }
}

function highestContiguous(download: RelayDownload): number {
  let idx = download.lastAcked + 1;
  while (download.received.has(idx)) idx += 1;
  return idx - 1;
}

function flushAck(
  download: RelayDownload,
  sendMessage: (message: unknown) => void,
): void {
  if (download.ackTimer) {
    clearTimeout(download.ackTimer);
    download.ackTimer = null;
  }
  const through = highestContiguous(download);
  if (through <= download.lastAcked) return;
  download.lastAcked = through;
  sendMessage({
    type: 'FILE_ACK',
    transferId: download.transferId,
    chunkIndex: through,
    totalChunks: download.totalChunks,
  });
}

function scheduleAck(
  download: RelayDownload,
  sendMessage: (message: unknown) => void,
): void {
  if (download.ackTimer) return;
  download.ackTimer = setTimeout(() => {
    download.ackTimer = null;
    flushAck(download, sendMessage);
  }, 100);
}

function completeDownload(
  download: RelayDownload,
  dispatch: React.Dispatch<AppAction>,
): void {
  if (download.ackTimer) clearTimeout(download.ackTimer);
  downloads.delete(download.transferId);

  try {
    const blob = new Blob([download.buffer], { type: download.fileType });
    const objectUrl = URL.createObjectURL(blob);
    dispatch({
      type: 'TRANSFER_COMPLETE',
      payload: {
        transferId: download.transferId,
        fileBlob: blob,
        objectUrl,
      },
    });
  } catch (err) {
    dispatch({
      type: 'TRANSFER_ERROR',
      payload: {
        transferId: download.transferId,
        error: err instanceof Error ? err.message : '无法重组文件',
      },
    });
  }
}

function handleFileAck(
  msg: FileAckMessage,
  dispatch: React.Dispatch<AppAction>,
): void {
  const upload = uploads.get(msg.transferId);
  if (!upload) return;
  const through = msg.chunkIndex ?? 0;
  upload.ackedThrough = Math.max(upload.ackedThrough, through);
  dispatch({
    type: 'TRANSFER_PROGRESS',
    payload: {
      transferId: upload.transferId,
      receivedChunks: upload.ackedThrough + 1,
    },
  });
  if (through + 1 >= upload.totalChunks) {
    upload.completed = true;
    uploads.delete(upload.transferId);
    dispatch({
      type: 'TRANSFER_COMPLETE',
      payload: { transferId: upload.transferId, fileBlob: new Blob(), objectUrl: '' },
    });
  }
}

function handleResumeState(
  msg: ResumeStateMessage,
  dispatch: React.Dispatch<AppAction>,
): void {
  const upload = uploads.get(msg.transferId);
  if (!upload) return;
  try {
    const firstMissing = firstMissingChunk(msg.have, msg.totalChunks);
    if (firstMissing >= upload.totalChunks) {
      upload.completed = true;
      uploads.delete(upload.transferId);
      dispatch({
        type: 'TRANSFER_COMPLETE',
        payload: { transferId: upload.transferId, fileBlob: new Blob(), objectUrl: '' },
      });
      return;
    }
    upload.restartFrom =
      upload.restartFrom === null
        ? firstMissing
        : Math.min(upload.restartFrom, firstMissing);
  } catch {
    // Ignore malformed bitmap; the sequential send can still finish.
  }
}

export function createRelayUpload(
  transferId: string,
  file: File,
  totalChunks: number,
): RelayUpload {
  const task: RelayUpload = {
    transferId,
    file,
    totalChunks,
    nextChunk: 0,
    restartFrom: null,
    ackedThrough: -1,
    completed: false,
    failed: false,
    error: null,
  };
  uploads.set(transferId, task);
  return task;
}

export function markUploadFailed(transferId: string, error: string): void {
  const upload = uploads.get(transferId);
  if (upload) {
    upload.failed = true;
    upload.error = error;
  }
}

/** Send all chunks, honoring resume rollbacks and waiting for final ACK. */
export async function runRelayUpload(
  task: RelayUpload,
  io: RelayUploadIO,
  dispatch: React.Dispatch<AppAction>,
): Promise<void> {
  let ackDeadline: number | null = null;
  let lastAcked = -1;
  let lastProgress = 0;

  for (;;) {
    if (task.failed) {
      throw new Error(task.error ?? '传输已中止');
    }
    if (task.completed) return;

    if (task.restartFrom !== null) {
      task.nextChunk = task.restartFrom;
      task.restartFrom = null;
    }

    while (task.nextChunk < task.totalChunks) {
      if (task.failed) throw new Error(task.error ?? '传输已中止');
      if (!(await io.waitForOpen(30_000))) {
        throw new Error('中继连接已断开，请重试');
      }

      const index = task.nextChunk;
      const start = index * RELAY_CHUNK_SIZE;
      const end = Math.min(start + RELAY_CHUNK_SIZE, task.file.size);
      const bytes = new Uint8Array(await task.file.slice(start, end).arrayBuffer());
      const frame = encodeDataFrame(
        {
          transferId: task.transferId,
          chunkIndex: index,
          totalChunks: task.totalChunks,
          crc32: crc32(bytes),
          flags: 0,
        },
        bytes,
      );
      if (!io.sendBinary(frame)) {
        // The socket dropped between the wait and send; retry the same chunk.
        await sleep(50);
        continue;
      }
      task.nextChunk = index + 1;

      if (task.nextChunk - lastProgress >= 8 || task.nextChunk === task.totalChunks) {
        lastProgress = task.nextChunk;
        dispatch({
          type: 'TRANSFER_PROGRESS',
          payload: {
            transferId: task.transferId,
            // Only report receiver-confirmed chunks so the sender's progress
            // never runs ahead of what the other device actually has.
            receivedChunks: Math.min(task.totalChunks, task.ackedThrough + 1),
          },
        });
      }

      // Bound the socket buffer so a slow consumer cannot balloon memory.
      while (io.bufferedAmount() > 8 * 1024 * 1024 && !task.failed) {
        if (!(await io.waitForOpen(30_000))) throw new Error('中继连接已断开，请重试');
        await sleep(20);
      }
      // Yield so keyboard/rendering work and resume messages are processed.
      if (index % 4 === 0) await sleep(0);
    }

    if (task.restartFrom !== null) {
      ackDeadline = null;
      continue;
    }
    if (task.completed) return;
    if (ackDeadline === null) ackDeadline = Date.now() + 120_000;
    // A slow-but-alive receiver keeps extending the deadline.
    if (task.ackedThrough !== lastAcked) {
      lastAcked = task.ackedThrough;
      ackDeadline = Date.now() + 120_000;
    }
    if (Date.now() > ackDeadline) {
      throw new Error('等待接收方确认超时');
    }
    await sleep(100);
  }
}

/** Ask the relay for the ACK bitmap of every active download after reconnect. */
export function requestRelayResume(
  sendMessage: (message: unknown) => void,
): void {
  for (const download of downloads.values()) {
    if (download.token && download.received.size < download.totalChunks) {
      sendMessage({
        type: 'RESUME_REQUEST',
        transferId: download.transferId,
        token: download.token,
      });
    }
  }
}

function failTransfer(
  transferId: string,
  error: string,
  dispatch: React.Dispatch<AppAction>,
): void {
  markUploadFailed(transferId, error);
  const download = downloads.get(transferId);
  if (download?.ackTimer) clearTimeout(download.ackTimer);
  downloads.delete(transferId);
  dispatch({ type: 'TRANSFER_ERROR', payload: { transferId, error } });
}

export function resetFileTransferState(): void {
  for (const download of downloads.values()) {
    if (download.ackTimer) clearTimeout(download.ackTimer);
  }
  downloads.clear();
  uploads.clear();
  p2pDownloads.clear();
}
