import { relayHttpBase } from './admission';

export interface TransferRecord {
  id: string;
  roomCode: string;
  fileName: string;
  fileSize: number;
  mimeType: string;
  totalChunks: number;
  bytesRelayed: number;
  chunksAcked: number;
  transport: string;
  status: 'active' | 'complete' | 'failed' | 'aborted';
  error?: string;
  checksumSha256?: string;
  startedAt: number;
  finishedAt?: number;
}

export interface TransferList {
  items: TransferRecord[];
  nextCursor?: string;
}

export interface TransferSummary {
  count: number;
  completed: number;
  failed: number;
  active: number;
  bytesTotal: number;
  p50DurationMs: number;
  p95DurationMs: number;
  failureReasons: Record<string, number>;
}

async function getJSON<T>(url: string): Promise<T> {
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), 10_000);
  try {
    const res = await fetch(url, { signal: controller.signal });
    if (!res.ok) {
      let message = `HTTP ${res.status}`;
      try {
        const body = (await res.json()) as { error?: string };
        if (body?.error) message = body.error;
      } catch {
        // keep status text
      }
      throw new Error(message);
    }
    return (await res.json()) as T;
  } finally {
    clearTimeout(timer);
  }
}

export function fetchTransfers(
  relayUrl: string,
  options: { status?: string; limit?: number; cursor?: string } = {},
): Promise<TransferList> {
  const base = relayHttpBase(relayUrl);
  if (!base) return Promise.reject(new Error('未配置中继服务器地址'));
  const params = new URLSearchParams();
  if (options.status) params.set('status', options.status);
  params.set('limit', String(options.limit ?? 30));
  if (options.cursor) params.set('cursor', options.cursor);
  return getJSON<TransferList>(`${base}/api/v1/transfers?${params.toString()}`);
}

export function fetchSummary(
  relayUrl: string,
  window = '24h',
): Promise<{ window: string; since: string; summary: TransferSummary }> {
  const base = relayHttpBase(relayUrl);
  if (!base) return Promise.reject(new Error('未配置中继服务器地址'));
  return getJSON(`${base}/api/v1/stats/summary?window=${encodeURIComponent(window)}`);
}
