export type RelayRole = 'sender' | 'receiver';

export { normalizeRelayUrl } from './admission';

export interface RelayClientCallbacks {
  onOpen: (reconnected: boolean) => void;
  onMessage: (data: unknown) => void;
  onBinary: (data: ArrayBuffer) => void;
  onReconnecting: (attempt: number) => void;
  onClose: (reason: string) => void;
  onError: (error: string) => void;
}

export interface RelayClientOptions {
  url: string;
  room: string;
  role: RelayRole;
  protocol?: number;
  getTicket: () => Promise<string>;
  callbacks: RelayClientCallbacks;
  maxReconnectAttempts?: number;
}

/**
 * WebSocket transport for the relay. Control frames are JSON text; file chunks
 * are protocol-v2 binary frames. An unexpected close is retried with a fresh
 * single-use ticket and capped exponential backoff.
 */
export class RelayClient {
  private readonly opts: RelayClientOptions;
  private ws: WebSocket | null = null;
  private stopped = false;
  private isOpen = false;
  private everOpened = false;
  private attempt = 0;
  private reconnectTimer: ReturnType<typeof setTimeout> | null = null;

  constructor(opts: RelayClientOptions) {
    this.opts = {
      protocol: 2,
      maxReconnectAttempts: 5,
      ...opts,
    };
  }

  start(): void {
    this.stopped = false;
    this.attempt = 0;
    void this.openSocket();
  }

  stop(): void {
    this.stopped = true;
    if (this.reconnectTimer !== null) {
      clearTimeout(this.reconnectTimer);
      this.reconnectTimer = null;
    }
    const ws = this.ws;
    this.ws = null;
    this.isOpen = false;
    if (ws) {
      ws.onopen = null;
      ws.onmessage = null;
      ws.onclose = null;
      ws.onerror = null;
      try {
        ws.close(1000, 'client closed');
      } catch {
        // already closed
      }
    }
  }

  get connected(): boolean {
    return this.isOpen;
  }

  get bufferedAmount(): number {
    return this.ws?.bufferedAmount ?? 0;
  }

  send(message: unknown): boolean {
    if (!this.ws || this.ws.readyState !== WebSocket.OPEN) return false;
    try {
      this.ws.send(JSON.stringify(message));
      return true;
    } catch {
      return false;
    }
  }

  sendBinary(data: ArrayBuffer): boolean {
    if (!this.ws || this.ws.readyState !== WebSocket.OPEN) return false;
    try {
      this.ws.send(data);
      return true;
    } catch {
      return false;
    }
  }

  /** Resolve once the socket is open, or false after the timeout. */
  waitUntilOpen(timeoutMs = 30_000): Promise<boolean> {
    if (this.isOpen) return Promise.resolve(true);
    return new Promise((resolve) => {
      const started = Date.now();
      const timer = setInterval(() => {
        if (this.isOpen) {
          clearInterval(timer);
          resolve(true);
        } else if (this.stopped || Date.now() - started >= timeoutMs) {
          clearInterval(timer);
          resolve(false);
        }
      }, 50);
    });
  }

  private async openSocket(): Promise<void> {
    if (this.stopped) return;

    let ticket: string;
    try {
      ticket = await this.opts.getTicket();
    } catch (err) {
      if (this.stopped) return;
      this.attempt += 1;
      this.opts.callbacks.onError(
        err instanceof Error ? err.message : '无法获取中继连接票据',
      );
      this.scheduleReconnect();
      return;
    }
    if (this.stopped) return;

    const base = this.opts.url.replace(/\/+$/, '').replace(/\/ws$/i, '');
    const wsUrl =
      `${base}/ws?room=${encodeURIComponent(this.opts.room)}` +
      `&role=${encodeURIComponent(this.opts.role)}` +
      `&protocol=${this.opts.protocol}` +
      `&ticket=${encodeURIComponent(ticket)}`;

    let ws: WebSocket;
    try {
      ws = new WebSocket(wsUrl);
    } catch (err) {
      this.opts.callbacks.onError(
        err instanceof Error ? `中继地址无效：${err.message}` : '中继地址无效',
      );
      this.attempt += 1;
      this.scheduleReconnect();
      return;
    }

    this.ws = ws;
    ws.binaryType = 'arraybuffer';

    ws.onopen = () => {
      if (this.stopped || this.ws !== ws) return;
      this.isOpen = true;
      this.attempt = 0;
      const reconnected = this.everOpened;
      this.everOpened = true;
      this.opts.callbacks.onOpen(reconnected);
    };

    ws.onmessage = (event: MessageEvent) => {
      if (this.ws !== ws) return;
      const data = event.data;
      if (typeof data === 'string') {
        try {
          const parsed: unknown = JSON.parse(data);
          const maybe = parsed as { type?: string; error?: string };
          if (maybe?.type === 'ERROR' && maybe.error) {
            this.opts.callbacks.onError(maybe.error);
          }
          this.opts.callbacks.onMessage(parsed);
        } catch {
          // ignore malformed control frames
        }
      } else if (data instanceof ArrayBuffer) {
        this.opts.callbacks.onBinary(data);
      }
    };

    ws.onerror = () => {
      // The close event carries the actionable state; onerror has no detail.
    };

    ws.onclose = (event: CloseEvent) => {
      if (this.ws !== ws) return;
      this.ws = null;
      this.isOpen = false;
      if (this.stopped) return;

      // Policy violation (bad ticket, limit breach, duplicate role) is not
      // retryable with the same intent.
      if (event.code === 1008 || event.code === 1003) {
        this.opts.callbacks.onError(event.reason || '中继连接被服务器拒绝');
        this.opts.callbacks.onClose(event.reason || 'relay rejected connection');
        return;
      }
      if (!this.everOpened) {
        this.opts.callbacks.onError('无法连接中继服务器');
      }
      this.attempt += 1;
      this.scheduleReconnect();
    };
  }

  private scheduleReconnect(): void {
    if (this.stopped) return;
    const max = this.opts.maxReconnectAttempts ?? 5;
    if (this.attempt > max) {
      this.opts.callbacks.onError('中继连接已断开，重连失败');
      this.opts.callbacks.onClose('reconnect attempts exhausted');
      return;
    }
    this.opts.callbacks.onReconnecting(this.attempt);
    const delay = Math.min(500 * 2 ** (this.attempt - 1), 8_000);
    this.reconnectTimer = setTimeout(() => {
      this.reconnectTimer = null;
      void this.openSocket();
    }, delay);
  }
}
