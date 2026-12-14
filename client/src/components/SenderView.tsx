import { useState, useRef, useEffect, useCallback } from 'react';
import {
  Box,
  Typography,
  Button,
  Paper,
  CircularProgress,
  IconButton,
} from '@mui/material';
import {
  ArrowBack as ArrowBackIcon,
  ContentCopy as CopyIcon,
  CheckCircle as CheckIcon,
  CloudUpload as UploadIcon,
  Refresh as RefreshIcon,
} from '@mui/icons-material';
import { animate, stagger } from 'animejs';
import { usePeer } from '../hooks/usePeer';
import { useFileTransfer } from '../hooks/useFileTransfer';
import { TransferList } from './TransferList';
import { RelayFallbackDialog } from './RelayFallbackDialog';

type SenderPhase = 'select' | 'waiting' | 'connected';

export function SenderView() {
  const {
    state,
    createPeer,
    resetAll,
    isConnected,
    connectRelay,
    prepareSenderRoom,
  } = usePeer();
  const { transfers, sendFiles, clearTransfers } = useFileTransfer();
  const fileInputRef = useRef<HTMLInputElement>(null);
  const [selectedFiles, setSelectedFiles] = useState<File[]>([]);
  const [copied, setCopied] = useState(false);
  const [phase, setPhase] = useState<SenderPhase>('select');
  const [showRelayFallback, setShowRelayFallback] = useState(false);

  const code = state.code;

  useEffect(() => {
    if (isConnected && phase === 'waiting') {
      // eslint-disable-next-line react-hooks/set-state-in-effect
      setPhase('connected');
      setShowRelayFallback(false);
    }
  }, [isConnected, phase]);

  // When connection opens and we have pending files, send them
  useEffect(() => {
    if (isConnected && selectedFiles.length > 0) {
      sendFiles(selectedFiles);
      // eslint-disable-next-line react-hooks/set-state-in-effect
      setSelectedFiles([]);
    }
  }, [isConnected, selectedFiles, sendFiles]);

  // Connection timeout: start when receiver connects (both sides entered code)
  useEffect(() => {
    if (state.connection.status === 'connecting' && state.transportMode !== 'relay') {
      const timer = setTimeout(() => {
        setShowRelayFallback(true);
      }, 15000);
      return () => clearTimeout(timer);
    }
  }, [state.connection.status, state.transportMode]);

  const handleFileSelect = useCallback(
    async (e: React.ChangeEvent<HTMLInputElement>) => {
      const files = e.target.files;
      if (!files || files.length === 0) return;

      const fileList = Array.from(files);
      setSelectedFiles(fileList);
      let roomCode: string | undefined;
      try {
        roomCode = await prepareSenderRoom();
      } catch {
        // The relay may be unavailable; P2P with a locally generated code is
        // still usable, but relay fallback will report the admission error.
        roomCode = undefined;
      }
      createPeer({ sender: true, code: roomCode });
      setPhase('waiting');
    },
    [createPeer, prepareSenderRoom],
  );

  const handleCopy = useCallback(async () => {
    if (!code) return;
    try {
      await navigator.clipboard.writeText(code);
      setCopied(true);
      setTimeout(() => setCopied(false), 2000);
    } catch {
      // Clipboard API unavailable
    }
  }, [code]);

  const handleBack = useCallback(() => {
    resetAll();
    setSelectedFiles([]);
    setPhase('select');
    setShowRelayFallback(false);
  }, [resetAll]);

  const handleNewTransfer = useCallback(() => {
    clearTransfers();
    setPhase('select');
  }, [clearTransfers]);

  const handleUseRelay = useCallback(() => {
    setShowRelayFallback(false);
    if (code) {
      connectRelay(code, 'sender');
    }
  }, [code, connectRelay]);

  const handleRetryP2P = useCallback(() => {
    setShowRelayFallback(false);
    createPeer({ sender: true, code: code ?? undefined });
  }, [code, createPeer]);

  const codeDigits = code ? code.split('') : [];

  useEffect(() => {
    if (code && code.length === 6) {
      animate('.code-digit', {
        scale: [0, 1],
        opacity: [0, 1],
        translateY: [20, 0],
        delay: stagger(80),
        easing: 'easeOutElastic(1, .5)',
        duration: 800,
      });
    }
  }, [code]);

  const peerError = state.peer.status === 'error';

  return (
    <Box className="view-container" sx={{ flex: 1, display: 'flex', flexDirection: 'column', gap: 3 }}>
      {/* Header */}
      <Box sx={{ display: 'flex', alignItems: 'center', gap: 1 }}>
        <IconButton onClick={handleBack} edge="start">
          <ArrowBackIcon />
        </IconButton>
        <Typography variant="h6">发送文件</Typography>
      </Box>

      {/* Phase: File Select */}
      {phase === 'select' && (
        <Box
          sx={{
            flex: 1,
            display: 'flex',
            flexDirection: 'column',
            alignItems: 'center',
            justifyContent: 'center',
            gap: 3,
          }}
        >
          <UploadIcon sx={{ fontSize: 64, color: 'primary.main' }} />
          <Typography variant="h6" color="text.secondary">
            选择要发送的文件
          </Typography>
          <Typography variant="body2" color="text.secondary">
            支持任意格式，单文件最大 500MB
          </Typography>
          <Button
            variant="contained"
            size="large"
            onClick={() => fileInputRef.current?.click()}
            startIcon={<UploadIcon />}
          >
            选择文件
          </Button>
          <input
            ref={fileInputRef}
            type="file"
            multiple
            hidden
            onChange={handleFileSelect}
          />
        </Box>
      )}

      {/* Phase: Waiting for connection */}
      {phase === 'waiting' && (
        <Box
          sx={{
            flex: 1,
            display: 'flex',
            flexDirection: 'column',
            alignItems: 'center',
            gap: 3,
          }}
        >
          <Typography variant="subtitle1" color="text.secondary">
            您的传输验证码
          </Typography>

          {/* 6-digit code display - single row, responsive */}
          <Box
            sx={{
              display: 'grid',
              gridTemplateColumns: 'repeat(6, 1fr)',
              gap: { xs: 1, sm: 1.5 },
              width: '100%',
              // 6 × 72 + 5 × 12 = 492，桌面端保持原有尺寸
              maxWidth: 492,
            }}
          >
            {codeDigits.map((digit, i) => (
              <Paper
                key={i}
                className="code-digit"
                sx={{
                  width: '100%',
                  aspectRatio: '1 / 1',
                  display: 'flex',
                  alignItems: 'center',
                  justifyContent: 'center',
                  bgcolor: 'primary.main',
                  color: 'white',
                }}
              >
                <Typography
                  variant="h4"
                  sx={{
                    fontFamily: '"Nunito", "Roboto", sans-serif',
                    fontWeight: 800,
                    fontSize: 'clamp(1.5rem, 9vw, 2.125rem)',
                    lineHeight: 1,
                  }}
                >
                  {digit}
                </Typography>
              </Paper>
            ))}
          </Box>

          <Button
            variant="outlined"
            size="small"
            startIcon={copied ? <CheckIcon /> : <CopyIcon />}
            onClick={handleCopy}
          >
            {copied ? '已复制' : '复制验证码'}
          </Button>

          {state.relay.status === 'connecting' ? (
            <Box sx={{ display: 'flex', alignItems: 'center', gap: 1 }}>
              <CircularProgress size={20} />
              <Typography variant="body2" color="text.secondary">
                正在连接中继服务器...
              </Typography>
            </Box>
          ) : state.relay.status === 'error' ? (
            <Box sx={{ textAlign: 'center' }}>
              <Typography color="error" gutterBottom>
                {state.relay.error || '中继连接失败'}
              </Typography>
              <Button
                variant="outlined"
                startIcon={<RefreshIcon />}
                onClick={handleUseRelay}
              >
                重试中继
              </Button>
            </Box>
          ) : peerError ? (
            <Box sx={{ textAlign: 'center' }}>
              <Typography color="error" gutterBottom>
                {state.peer.error || '创建连接失败'}
              </Typography>
              <Button
                variant="outlined"
                startIcon={<RefreshIcon />}
                onClick={() => {
                  createPeer({ sender: true, code: code ?? undefined });
                }}
              >
                重试
              </Button>
            </Box>
          ) : (
            <Box sx={{ display: 'flex', alignItems: 'center', gap: 1 }}>
              <CircularProgress size={20} />
              <Typography variant="body2" color="text.secondary">
                等待接收方连接...
              </Typography>
            </Box>
          )}

          {selectedFiles.length > 0 && (
            <Paper variant="outlined" sx={{ p: 2, width: '100%', maxWidth: 320 }}>
              <Typography variant="caption" color="text.secondary" gutterBottom>
                已选文件
              </Typography>
              {selectedFiles.map((f, i) => (
                <Typography key={i} variant="body2" noWrap>
                  {f.name}{' '}
                  <Typography component="span" variant="caption" color="text.secondary">
                    ({f.size < 1024 * 1024
                      ? `${(f.size / 1024).toFixed(1)} KB`
                      : `${(f.size / (1024 * 1024)).toFixed(1)} MB`})
                  </Typography>
                </Typography>
              ))}
            </Paper>
          )}

          {/* Relay fallback dialog */}
          <RelayFallbackDialog
            open={showRelayFallback}
            code={code}
            role="sender"
            onUseRelay={handleUseRelay}
            onRetryP2P={handleRetryP2P}
            onCancel={handleBack}
          />
        </Box>
      )}

      {/* Phase: Connected / Transferring */}
      {phase === 'connected' && (
        <Box sx={{ flex: 1, display: 'flex', flexDirection: 'column', gap: 2 }}>
          <Box sx={{ display: 'flex', alignItems: 'center', gap: 1 }}>
            <CheckIcon color="success" />
            <Typography color="success.main" sx={{ fontWeight: 500 }}>
              已连接
              {state.transportMode === 'relay' && (
                <Typography component="span" variant="caption" color="text.secondary" sx={{ ml: 1 }}>
                  (中继模式)
                </Typography>
              )}
            </Typography>
          </Box>

          <TransferList transfers={transfers} />

          <Button variant="outlined" onClick={handleNewTransfer} sx={{ mt: 1 }}>
            新建传输
          </Button>
        </Box>
      )}
    </Box>
  );
}
