import { useReducer, useRef, useCallback, useEffect } from 'react';
import { Peer } from 'peerjs';
import type { DataConnection } from 'peerjs';
import {
  PeerContext,
  peerReducer,
  initialState,
  type PeerContextValue,
} from './reducer';
import {
  SIGNALING_SERVER,
  SIGNALING_PORT,
  SIGNALING_SECURE,
  MAX_COLLISION_RETRIES,
  RELAY_SERVER_URL,
  RELAY_PROTOCOL_VERSION,
  type AppState,
} from '../types';
import {
  handleIncomingMessage,
  handleRelayBinary,
  requestRelayResume,
  resetFileTransferState,
} from '../utils/fileTransfer';
import { generateCode, isCollisionError } from '../utils/code';
import { RelayClient } from '../utils/relayClient';
import { claimRelayTicket, createRelayRoom } from '../utils/admission';
import { loadSettings } from '../utils/storage';

function getRelayUrl(): string {
  return (loadSettings().relayUrl || RELAY_SERVER_URL || '').trim();
}

function createPeerOptions(signalingConfig: NonNullable<AppState['signalingConfig']> | null) {
  const cfg = signalingConfig ?? {
    host: SIGNALING_SERVER,
    port: SIGNALING_PORT,
    secure: SIGNALING_SECURE,
    path: import.meta.env.VITE_SIGNALING_PATH || '/',
  };
  return {
    host: cfg.host,
    port: cfg.port,
    secure: cfg.secure,
    path: cfg.path,
    debug: import.meta.env.DEV ? 2 : 0,
  };
}

export function PeerProvider({ children }: { children: React.ReactNode }) {
  const [state, dispatch] = useReducer(peerReducer, initialState, () => {
    const stored = loadSettings();
    return {
      ...initialState,
      signalingConfig: stored.signalingHost
        ? {
            host: stored.signalingHost,
            port: stored.signalingPort ?? SIGNALING_PORT,
            secure: stored.signalingSecure ?? SIGNALING_SECURE,
            path: stored.signalingPath ?? '/',
          }
        : null,
    };
  });
  const peerRef = useRef<Peer | null>(null);
  const connRef = useRef<DataConnection | null>(null);
  const relayClientRef = useRef<RelayClient | null>(null);
  const senderTicketRef = useRef<{ room: string; ticket: string } | null>(null);
  const attemptCreatePeerRef = useRef<
    (sender: boolean, code?: string, retriesLeft?: number) => void
  >(() => {});
  const connectionTimeoutRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  const clearConnectionTimeout = useCallback(() => {
    if (connectionTimeoutRef.current !== null) {
      clearTimeout(connectionTimeoutRef.current);
      connectionTimeoutRef.current = null;
    }
  }, []);

  const setupConnection = useCallback((conn: DataConnection) => {
    connRef.current = conn;
    dispatch({
      type: 'CONNECTION_CONNECTING',
      payload: { remotePeerId: conn.peer },
    });

    conn.on('open', () => {
      clearConnectionTimeout();
      dispatch({
        type: 'CONNECTION_OPEN',
        payload: { remotePeerId: conn.peer },
      });
      dispatch({
        type: 'SET_TRANSPORT_MODE',
        payload: { mode: 'p2p' },
      });
    });

    const sendControl = (message: unknown) => {
      try {
        conn.send(message);
      } catch {
        // Connection closed between send attempts.
      }
    };
    const handleFrame = (frame: ArrayBuffer) => {
      handleRelayBinary(frame, dispatch, sendControl);
    };

    conn.on('data', (data: unknown) => {
      // Protocol-v2 file chunks arrive as binary frames in both P2P and relay
      // mode; everything else is a JSON control message.
      if (data instanceof ArrayBuffer) {
        handleFrame(data);
        return;
      }
      if (ArrayBuffer.isView(data)) {
        const view = data as ArrayBufferView;
        handleFrame(view.buffer.slice(view.byteOffset, view.byteOffset + view.byteLength) as ArrayBuffer);
        return;
      }
      if (typeof Blob !== 'undefined' && data instanceof Blob) {
        void data.arrayBuffer().then(handleFrame);
        return;
      }
      handleIncomingMessage(data, conn.peer, dispatch);
    });

    conn.on('close', () => {
      dispatch({ type: 'CONNECTION_CLOSED' });
      connRef.current = null;
    });

    conn.on('error', (err) => {
      dispatch({
        type: 'CONNECTION_ERROR',
        payload: { error: err.message },
      });
    });
  }, [clearConnectionTimeout]);

  const attemptCreatePeer = useCallback(
    (sender: boolean, code?: string, retriesLeft = MAX_COLLISION_RETRIES) => {
      const peerId = sender ? (code ?? generateCode()) : undefined;

      const peer = peerId
        ? new Peer(peerId, createPeerOptions(state.signalingConfig))
        : new Peer(createPeerOptions(state.signalingConfig));
      peerRef.current = peer;

      peer.on('open', (id: string) => {
        if (sender && state.mode === 'sender') {
          dispatch({ type: 'PEER_READY', payload: { id } });
        } else if (!sender) {
          dispatch({ type: 'PEER_READY', payload: { id } });
        }
      });

      peer.on('connection', (conn: DataConnection) => {
        setupConnection(conn);
      });

      peer.on('error', (err) => {
        if (sender && isCollisionError(err) && retriesLeft > 0) {
          peer.destroy();
          dispatch({ type: 'PEER_COLLISION' });
          const newCode = generateCode();
          dispatch({
            type: 'SET_MODE',
            payload: { mode: 'sender', code: newCode },
          });
          attemptCreatePeerRef.current(sender, newCode, retriesLeft - 1);
        } else {
          dispatch({
            type: 'PEER_ERROR',
            payload: { error: err.message },
          });
        }
      });

      peer.on('disconnected', () => {
        // PeerJS may reconnect automatically
      });
    },
    [state.mode, state.signalingConfig, setupConnection],
  );

  useEffect(() => {
    attemptCreatePeerRef.current = attemptCreatePeer;
  }, [attemptCreatePeer]);

  const createPeer = useCallback(
    (options: { sender: boolean; code?: string }) => {
      // Clean up existing peer, connection, and relay
      if (relayClientRef.current) {
        relayClientRef.current.stop();
        relayClientRef.current = null;
      }
      dispatch({ type: 'RELAY_CLOSED' });
      dispatch({ type: 'SET_TRANSPORT_MODE', payload: { mode: null } });

      if (peerRef.current) {
        peerRef.current.destroy();
        peerRef.current = null;
      }
      if (connRef.current) {
        connRef.current.close();
        connRef.current = null;
      }

      if (options.sender) {
        const code = options.code ?? generateCode();
        if (!state.code) {
          dispatch({
            type: 'SET_MODE',
            payload: { mode: 'sender', code },
          });
        }
        attemptCreatePeer(true, code);
      } else {
        attemptCreatePeer(false);
      }
    },
    [attemptCreatePeer, state.code],
  );

  const connectToPeer = useCallback(
    (remoteId: string) => {
      if (!peerRef.current || !remoteId.trim()) return;

      const trimmed = remoteId.trim();
      dispatch({
        type: 'CONNECTION_CONNECTING',
        payload: { remotePeerId: trimmed },
      });

      const conn = peerRef.current.connect(trimmed, { reliable: true });
      setupConnection(conn);
    },
    [setupConnection],
  );

  const prepareSenderRoom = useCallback(async (): Promise<string> => {
    const relayUrl = getRelayUrl();
    if (!relayUrl) {
      throw new Error('未配置中继服务器地址');
    }
    const admission = await createRelayRoom(relayUrl);
    senderTicketRef.current = {
      room: admission.roomCode,
      ticket: admission.ticket,
    };
    dispatch({
      type: 'SET_MODE',
      payload: { mode: 'sender', code: admission.roomCode },
    });
    return admission.roomCode;
  }, []);

  const connectRelay = useCallback(
    (room: string, role: 'sender' | 'receiver') => {
      // Clean up any existing peer/connection before switching transports.
      if (peerRef.current) {
        peerRef.current.destroy();
        peerRef.current = null;
      }
      if (connRef.current) {
        connRef.current.close();
        connRef.current = null;
      }
      if (relayClientRef.current) {
        relayClientRef.current.stop();
        relayClientRef.current = null;
      }

      const relayUrl = getRelayUrl();
      dispatch({ type: 'RELAY_CONNECTING' });
      dispatch({ type: 'SET_TRANSPORT_MODE', payload: { mode: 'relay' } });
      dispatch({
        type: 'CONNECTION_CONNECTING',
        payload: { remotePeerId: `relay:${room}` },
      });

      if (!relayUrl) {
        dispatch({ type: 'RELAY_ERROR', payload: { error: '未配置中继服务器地址' } });
        dispatch({ type: 'CONNECTION_ERROR', payload: { error: '未配置中继服务器地址' } });
        return;
      }

      const getTicket = async (): Promise<string> => {
        if (role === 'sender' && senderTicketRef.current?.room === room) {
          // Tickets are single-use. Consume the pre-issued one exactly once;
          // reconnects fetch a fresh ticket below.
          const ticket = senderTicketRef.current.ticket;
          senderTicketRef.current = null;
          return ticket;
        }
        const admission = await claimRelayTicket(relayUrl, room, role);
        return admission.ticket;
      };

      const client = new RelayClient({
        url: relayUrl,
        room,
        role,
        protocol: RELAY_PROTOCOL_VERSION,
        getTicket,
        callbacks: {
          onOpen: (reconnected) => {
            dispatch({ type: 'RELAY_OPEN' });
            dispatch({ type: 'SET_TRANSPORT_MODE', payload: { mode: 'relay' } });
            dispatch({
              type: 'CONNECTION_OPEN',
              payload: { remotePeerId: `relay:${room}` },
            });
            if (reconnected) {
              requestRelayResume((message) => {
                relayClientRef.current?.send(message);
              });
            }
          },
          onReconnecting: () => {
            dispatch({ type: 'RELAY_CONNECTING' });
            dispatch({
              type: 'CONNECTION_CONNECTING',
              payload: { remotePeerId: `relay:${room}` },
            });
          },
          onMessage: (data: unknown) => {
            if (
              data &&
              typeof data === 'object' &&
              (data as { type?: string }).type === 'ERROR'
            ) {
              dispatch({
                type: 'RELAY_ERROR',
                payload: {
                  error: (data as { error?: string }).error ?? '中继服务器错误',
                },
              });
            }
            handleIncomingMessage(data, `relay:${room}`, dispatch);
          },
          onBinary: (data: ArrayBuffer) => {
            handleRelayBinary(data, dispatch, (message) => {
              relayClientRef.current?.send(message);
            });
          },
          onClose: (reason) => {
            if (relayClientRef.current === client) {
              relayClientRef.current = null;
            }
            dispatch({ type: 'RELAY_CLOSED' });
            dispatch({ type: 'CONNECTION_CLOSED' });
            if (reason) {
              dispatch({ type: 'RELAY_ERROR', payload: { error: reason } });
            }
          },
          onError: (error) => {
            dispatch({ type: 'RELAY_ERROR', payload: { error } });
          },
        },
      });
      relayClientRef.current = client;
      client.start();
    },
    [],
  );

  const disconnectRelay = useCallback(() => {
    if (relayClientRef.current) {
      relayClientRef.current.stop();
      relayClientRef.current = null;
    }
    dispatch({ type: 'RELAY_CLOSED' });
    dispatch({ type: 'SET_TRANSPORT_MODE', payload: { mode: null } });
  }, []);

  const sendMessage = useCallback((message: unknown) => {
    if (relayClientRef.current) {
      relayClientRef.current.send(message);
    } else if (connRef.current) {
      connRef.current.send(message);
    }
  }, []);

  const sendBinaryData = useCallback((data: ArrayBuffer): boolean => {
    const client = relayClientRef.current;
    if (client) return client.sendBinary(data);
    const conn = connRef.current;
    if (!conn?.open) return false;
    try {
      conn.send(data);
      return true;
    } catch {
      return false;
    }
  }, []);

  const waitForTransportOpen = useCallback((timeoutMs = 30_000): Promise<boolean> => {
    const client = relayClientRef.current;
    if (client) return client.waitUntilOpen(timeoutMs);

    const conn = connRef.current;
    if (!conn) return Promise.resolve(false);
    if (conn.open) return Promise.resolve(true);
    return new Promise((resolve) => {
      const started = Date.now();
      const timer = setInterval(() => {
        if (conn.open) {
          clearInterval(timer);
          resolve(true);
        } else if (connRef.current !== conn || Date.now() - started >= timeoutMs) {
          clearInterval(timer);
          resolve(false);
        }
      }, 50);
    });
  }, []);

  const getBufferedAmount = useCallback((): number => {
    const client = relayClientRef.current;
    if (client) return client.bufferedAmount;
    return connRef.current?.dataChannel?.bufferedAmount ?? 0;
  }, []);

  const resetAll = useCallback(() => {
    clearConnectionTimeout();
    if (relayClientRef.current) {
      relayClientRef.current.stop();
      relayClientRef.current = null;
    }
    if (connRef.current) {
      connRef.current.close();
      connRef.current = null;
    }
    if (peerRef.current) {
      peerRef.current.destroy();
      peerRef.current = null;
    }
    senderTicketRef.current = null;
    resetFileTransferState();
    dispatch({ type: 'RESET' });
  }, [clearConnectionTimeout]);

  useEffect(() => {
    return () => {
      clearConnectionTimeout();
      relayClientRef.current?.stop();
    };
  }, [clearConnectionTimeout]);

  const value: PeerContextValue = {
    state,
    dispatch,
    createPeer,
    connectToPeer,
    sendMessage,
    resetAll,
    connectRelay,
    disconnectRelay,
    prepareSenderRoom,
    sendBinaryData,
    waitForTransportOpen,
    getBufferedAmount,
  };

  return (
    <PeerContext.Provider value={value}>{children}</PeerContext.Provider>
  );
}
