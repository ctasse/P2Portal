import { useContext, useCallback, useRef } from 'react';
import { PeerContext } from '../context/reducer';
import { generateId, sanitizeFileName } from '../utils/chunking';
import {
  createRelayUpload,
  markUploadFailed,
  resetFileTransferState,
  runRelayUpload,
} from '../utils/fileTransfer';
import {
  MAX_FILE_SIZE,
  RELAY_CHUNK_SIZE,
  RELAY_MAX_SIZE,
  RELAY_PROTOCOL_VERSION,
} from '../types';
import type { FileInfoMessage } from '../types';

export function useFileTransfer() {
  const ctx = useContext(PeerContext);
  if (!ctx) throw new Error('useFileTransfer must be used within PeerProvider');

  const {
    state,
    dispatch,
    sendMessage,
    sendBinaryData,
    waitForTransportOpen,
    getBufferedAmount,
  } = ctx;
  const activeTransfers = useRef<Map<string, boolean>>(new Map());

  const sendFiles = useCallback(
    async (files: FileList | File[]) => {
      const fileArray = Array.from(files);

      for (const file of fileArray) {
        if (file.size > MAX_FILE_SIZE) {
          dispatch({
            type: 'TRANSFER_ERROR',
            payload: {
              transferId: generateId(),
              error: `File "${file.name}" exceeds 500MB limit`,
            },
          });
          continue;
        }
        if (file.size === 0) {
          dispatch({
            type: 'TRANSFER_ERROR',
            payload: {
              transferId: generateId(),
              error: `File "${file.name}" is empty`,
            },
          });
          continue;
        }
        if (state.transportMode === 'relay' && file.size > RELAY_MAX_SIZE) {
          dispatch({
            type: 'TRANSFER_ERROR',
            payload: {
              transferId: generateId(),
              error: `File "${file.name}" exceeds ${RELAY_MAX_SIZE / 1024 / 1024}MB relay limit`,
            },
          });
          continue;
        }

        const transferId = generateId();
        const fileName = sanitizeFileName(file.name);
        // Both transports use protocol-v2 binary frames with the same 64 KiB
        // chunk size, so the receiver can share one reassembly path.
        const totalChunks = Math.ceil(file.size / RELAY_CHUNK_SIZE);

        dispatch({
          type: 'TRANSFER_INIT',
          payload: {
            transferId,
            direction: 'upload',
            fileName,
            fileType: file.type,
            fileSize: file.size,
            totalChunks,
            receivedChunks: 0,
            status: 'pending',
            error: null,
            remotePeerId: state.connection.remotePeerId ?? '',
          },
        });

        activeTransfers.current.set(transferId, true);
        try {
          dispatch({
            type: 'TRANSFER_PROGRESS',
            payload: { transferId, receivedChunks: 0 },
          });

          const info: FileInfoMessage = {
            type: 'FILE_INFO',
            transferId,
            fileName,
            fileType: file.type,
            fileSize: file.size,
            totalChunks,
            protocolVersion: RELAY_PROTOCOL_VERSION,
          };
          sendMessage(info);

          // Same binary uploader for P2P and relay: bounded send queue plus
          // final FILE_ACK from the receiver, so completion is real.
          const task = createRelayUpload(transferId, file, totalChunks);
          await runRelayUpload(
            task,
            {
              sendMessage,
              sendBinary: sendBinaryData,
              waitForOpen: waitForTransportOpen,
              bufferedAmount: getBufferedAmount,
            },
            dispatch,
          );
        } catch (err) {
          const message =
            err instanceof Error ? err.message : 'Failed to send file';
          markUploadFailed(transferId, message);
          dispatch({
            type: 'TRANSFER_ERROR',
            payload: { transferId, error: message },
          });
        } finally {
          activeTransfers.current.delete(transferId);
        }
      }
    },
    [
      sendMessage,
      sendBinaryData,
      waitForTransportOpen,
      getBufferedAmount,
      dispatch,
      state.connection.remotePeerId,
      state.transportMode,
    ],
  );

  const clearTransfers = useCallback(() => {
    for (const t of Object.values(state.transfers)) {
      if (t.objectUrl) URL.revokeObjectURL(t.objectUrl);
    }
    resetFileTransferState();
    dispatch({ type: 'RESET' });
  }, [state.transfers, dispatch]);

  const transfers = Object.values(state.transfers).sort(
    (a, b) => a.transferId.localeCompare(b.transferId),
  );

  return { transfers, sendFiles, clearTransfers };
}
