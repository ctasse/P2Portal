import type { RelayRole } from './relayClient';

export interface Admission {
  roomCode: string;
  role: RelayRole;
  ticket: string;
  expiresAt: string;
  protocol: number;
}

/**
 * Convert a user-entered relay address (ws://, wss://, http://, https:// or a
 * bare host) into the canonical ws(s) base URL.
 */
export function normalizeRelayUrl(raw: string): string {
  let url = raw.trim();
  if (!url) return '';

  if (!/^[a-z][a-z0-9+.-]*:\/\//i.test(url)) {
    url = `ws://${url}`;
  }
  url = url
    .replace(/^http:\/\//i, 'ws://')
    .replace(/^https:\/\//i, 'wss://')
    .replace(/\/+$/, '')
    .replace(/\/ws$/i, '');

  // A page served over https cannot open plain ws:// (mixed content); use wss
  // and let the reverse proxy terminate TLS.
  if (typeof window !== 'undefined' && window.location.protocol === 'https:') {
    url = url.replace(/^ws:\/\//i, 'wss://');
  }
  return url;
}

export function relayHttpBase(raw: string): string {
  const ws = normalizeRelayUrl(raw);
  if (!ws) return '';
  return ws.replace(/^ws:\/\//i, 'http://').replace(/^wss:\/\//i, 'https://');
}

async function parseError(res: Response): Promise<string> {
  try {
    const body = (await res.json()) as { error?: string };
    if (body?.error) return body.error;
  } catch {
    // fall through
  }
  return `HTTP ${res.status}`;
}

async function requestAdmission(
  base: string,
  path: string,
  body?: unknown,
): Promise<Admission> {
  const httpBase = relayHttpBase(base);
  if (!httpBase) throw new Error('中继服务器地址为空');

  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), 10_000);
  try {
    const res = await fetch(`${httpBase}${path}`, {
      method: 'POST',
      headers: body ? { 'Content-Type': 'application/json' } : undefined,
      body: body ? JSON.stringify(body) : undefined,
      signal: controller.signal,
    });
    if (!res.ok) {
      throw new Error(await parseError(res));
    }
    return (await res.json()) as Admission;
  } catch (err) {
    if (err instanceof DOMException && err.name === 'AbortError') {
      throw new Error('连接中继服务器超时', { cause: err });
    }
    throw err instanceof Error ? err : new Error('无法连接中继服务器', { cause: err });
  } finally {
    clearTimeout(timer);
  }
}

/** Reserve a server-generated room code and obtain the sender ticket. */
export function createRelayRoom(base: string): Promise<Admission> {
  return requestAdmission(base, '/api/v1/rooms');
}

/** Obtain a fresh ticket for an existing room. */
export function claimRelayTicket(
  base: string,
  room: string,
  role: RelayRole,
): Promise<Admission> {
  return requestAdmission(
    base,
    `/api/v1/rooms/${encodeURIComponent(room)}/tickets`,
    { role },
  );
}
