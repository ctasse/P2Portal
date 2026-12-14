import { useCallback, useEffect, useState } from 'react';
import {
  Alert,
  Box,
  Button,
  Chip,
  CircularProgress,
  Dialog,
  DialogActions,
  DialogContent,
  DialogTitle,
  Divider,
  IconButton,
  List,
  ListItem,
  MenuItem,
  Paper,
  TextField,
  Typography,
} from '@mui/material';
import {
  History as HistoryIcon,
  Refresh as RefreshIcon,
  Download as DownloadIcon,
} from '@mui/icons-material';
import { RELAY_SERVER_URL } from '../types';
import { loadSettings } from '../utils/storage';
import {
  fetchSummary,
  fetchTransfers,
  type TransferRecord,
  type TransferSummary,
} from '../utils/historyApi';

function formatBytes(bytes: number): string {
  if (bytes <= 0) return '0 B';
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  if (bytes < 1024 * 1024 * 1024) return `${(bytes / 1024 / 1024).toFixed(1)} MB`;
  return `${(bytes / 1024 / 1024 / 1024).toFixed(2)} GB`;
}

function formatTime(ms: number): string {
  try {
    return new Date(ms).toLocaleString();
  } catch {
    return '-';
  }
}

function statusColor(
  status: TransferRecord['status'],
): 'success' | 'error' | 'warning' | 'default' {
  switch (status) {
    case 'complete':
      return 'success';
    case 'failed':
    case 'aborted':
      return 'error';
    case 'active':
      return 'warning';
    default:
      return 'default';
  }
}

interface HistoryViewProps {
  open: boolean;
  onClose: () => void;
}

export function HistoryView({ open, onClose }: HistoryViewProps) {
  const relayUrl = (loadSettings().relayUrl || RELAY_SERVER_URL || '').trim();
  const [items, setItems] = useState<TransferRecord[]>([]);
  const [summary, setSummary] = useState<TransferSummary | null>(null);
  const [cursor, setCursor] = useState<string | undefined>();
  const [status, setStatus] = useState('');
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const load = useCallback(
    async (append = false, nextCursor?: string) => {
      if (!relayUrl) {
        setError('未配置中继服务器地址，无法读取传输历史');
        return;
      }
      setLoading(true);
      setError(null);
      try {
        const [list, stats] = await Promise.all([
          fetchTransfers(relayUrl, {
            status: status || undefined,
            limit: 30,
            cursor: nextCursor,
          }),
          fetchSummary(relayUrl, '24h'),
        ]);
        setSummary(stats.summary);
        const page = list.items ?? [];
        setItems((prev) => (append ? [...prev, ...page] : page));
        setCursor(list.nextCursor);
      } catch (err) {
        setError(err instanceof Error ? err.message : '读取传输历史失败');
      } finally {
        setLoading(false);
      }
    },
    [relayUrl, status],
  );

  useEffect(() => {
    if (!open) return;
    // Defer so the effect never synchronously schedules a render.
    const timer = setTimeout(() => {
      void load(false);
    }, 0);
    return () => clearTimeout(timer);
  }, [open, load]);

  const successRate =
    summary && summary.count > 0
      ? Math.round((summary.completed / summary.count) * 100)
      : 0;

  return (
    <Dialog open={open} onClose={onClose} maxWidth="md" fullWidth>
      <DialogTitle>
        <Box sx={{ display: 'flex', alignItems: 'center', gap: 1 }}>
          <HistoryIcon color="primary" />
          <span>传输历史</span>
          <Box sx={{ flex: 1 }} />
          <IconButton onClick={() => void load(false)} disabled={loading} aria-label="刷新">
            <RefreshIcon />
          </IconButton>
        </Box>
      </DialogTitle>
      <DialogContent dividers>
        {error && (
          <Alert severity="error" sx={{ mb: 2 }}>
            {error}
          </Alert>
        )}

        {summary && (
          <Box
            sx={{
              display: 'grid',
              gridTemplateColumns: {
                xs: 'repeat(2, 1fr)',
                sm: 'repeat(4, 1fr)',
              },
              gap: 1,
              mb: 2,
            }}
          >
            {[
              { label: '24h 传输', value: String(summary.count) },
              { label: '成功率', value: `${successRate}%` },
              { label: '总字节', value: formatBytes(summary.bytesTotal) },
              {
                label: 'P50 / P95',
                value: `${summary.p50DurationMs}ms / ${summary.p95DurationMs}ms`,
              },
            ].map((card) => (
              <Paper key={card.label} variant="outlined" sx={{ p: 1.5 }}>
                <Typography variant="caption" color="text.secondary">
                  {card.label}
                </Typography>
                <Typography variant="body1" sx={{ fontWeight: 600 }}>
                  {card.value}
                </Typography>
              </Paper>
            ))}
          </Box>
        )}

        <TextField
          select
          size="small"
          label="状态"
          value={status}
          onChange={(e) => setStatus(e.target.value)}
          sx={{ minWidth: 150, mb: 2 }}
        >
          <MenuItem value="">全部</MenuItem>
          <MenuItem value="complete">完成</MenuItem>
          <MenuItem value="active">传输中</MenuItem>
          <MenuItem value="failed">失败</MenuItem>
          <MenuItem value="aborted">已中止</MenuItem>
        </TextField>

        {loading && items.length === 0 ? (
          <Box sx={{ display: 'flex', justifyContent: 'center', py: 4 }}>
            <CircularProgress />
          </Box>
        ) : items.length === 0 ? (
          <Typography color="text.secondary" sx={{ textAlign: 'center', py: 4 }}>
            暂无传输记录
          </Typography>
        ) : (
          <List disablePadding>
            {items.map((item, index) => (
              <Box key={item.id}>
                <ListItem
                  sx={{
                    flexDirection: 'column',
                    alignItems: 'stretch',
                    gap: 0.5,
                    py: 1.5,
                  }}
                >
                  <Box sx={{ display: 'flex', alignItems: 'center', gap: 1 }}>
                    <Typography variant="body2" noWrap sx={{ flex: 1, minWidth: 0 }}>
                      {item.fileName}
                    </Typography>
                    <Chip
                      size="small"
                      label={item.status}
                      color={statusColor(item.status)}
                    />
                  </Box>
                  <Box
                    sx={{
                      display: 'flex',
                      flexWrap: 'wrap',
                      gap: 1.5,
                      color: 'text.secondary',
                    }}
                  >
                    <Typography variant="caption">
                      {formatBytes(item.fileSize)} · {item.chunksAcked}/{item.totalChunks} 片
                    </Typography>
                    <Typography variant="caption">房间 {item.roomCode}</Typography>
                    <Typography variant="caption">{formatTime(item.startedAt)}</Typography>
                    {item.error && (
                      <Typography variant="caption" color="error">
                        {item.error}
                      </Typography>
                    )}
                  </Box>
                </ListItem>
                {index < items.length - 1 && <Divider />}
              </Box>
            ))}
          </List>
        )}

        {cursor && (
          <Box sx={{ display: 'flex', justifyContent: 'center', mt: 2 }}>
            <Button
              variant="outlined"
              startIcon={<DownloadIcon />}
              disabled={loading}
              onClick={() => void load(true, cursor)}
            >
              加载更多
            </Button>
          </Box>
        )}
      </DialogContent>
      <DialogActions>
        <Button onClick={onClose}>关闭</Button>
      </DialogActions>
    </Dialog>
  );
}
