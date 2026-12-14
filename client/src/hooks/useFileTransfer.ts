import { useContext, useCallback, useRef } from 'react';
import { PeerContext } from '../context/reducer';
import { chunkFileStream, generateId, sanitizeFileName } from '../utils/chunking';
import {
  createRelayUpload,
  markUploadFailed,
  resetFileTransferState,
  runRelayUpload,
} from '../utils/fileTransfer';
import {
  CHUNK_SIZE,
  MAX_FILE_SIZE,
  RELAY_CHUNK_SIZE,
  RELAY_MAX_SIZE,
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
    waitForRelayOpen,
    getRelayBufferedAmount,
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
        const relay = state.transportMode === 'relay';
        const totalChunks = Math.ceil(
          file.size / (relay ? RELAY_CHUNK_SIZE : CHUNK_SIZE),
        );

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
          };
          sendMessage(info);

          if (relay) {
            const task = createRelayUpload(transferId, file, totalChunks);
            await runRelayUpload(
              task,
              {
                sendMessage,
                sendBinary: sendBinaryData,
                waitForOpen: waitForRelayOpen,
                bufferedAmount: getRelayBufferedAmount,
              },
              dispatch,
            );
            continue;
          }

          let sent = 0;
          for await (const chunk of chunkFileStream(file, transferId)) {
            if (!activeTransfers.current.get(transferId)) break;
            sendMessage(chunk);
            sent += 1;
            if (sent % 10 === 0 || sent === totalChunks) {
              dispatch({
                type: 'TRANSFER_PROGRESS',
                payload: { transferId, receivedChunks: sent },
              });
            }
            await new Promise((r) => setTimeout(r, 0));
          }

          if (activeTransfers.current.get(transferId)) {
            dispatch({
              type: 'TRANSFER_COMPLETE',
              payload: {
                transferId,
                fileBlob: new Blob(),
                objectUrl: '',
              },
            });
          }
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
      waitForRelayOpen,
      getRelayBufferedAmount,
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
