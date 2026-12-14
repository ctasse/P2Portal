package server

import (
	"encoding/base64"
	"sync"
)

// TransferTracker enforces the per-transfer byte limit. A single room owns one
// tracker; the tracker has its own lock so relay forwarding does not contend
// with room membership changes.
type TransferTracker struct {
	mu        sync.Mutex
	transfers map[string]*transferCount
	maxSize   int64
}

type transferCount struct {
	bytes    int64
	exceeded bool
}

func NewTransferTracker(maxSize int64) *TransferTracker {
	return &TransferTracker{
		transfers: make(map[string]*transferCount),
		maxSize:   maxSize,
	}
}

func (t *TransferTracker) MaxSize() int64 { return t.maxSize }

// Reset starts tracking a fresh transfer id (FILE_INFO) and is also the
// cleanup path for a completed/aborted transfer.
func (t *TransferTracker) Reset(transferID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.transfers, transferID)
}

// Cleanup removes transfer tracking for a given ID.
func (t *TransferTracker) Cleanup(transferID string) { t.Reset(transferID) }

// Received returns the bytes counted so far for a transfer.
func (t *TransferTracker) Received(transferID string) int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	if tc, ok := t.transfers[transferID]; ok {
		return tc.bytes
	}
	return 0
}

// TrackControl handles the legacy JSON FILE_CHUNK path and returns the number
// of file payload bytes (not base64 characters) for metrics.
func (t *TransferTracker) TrackControl(msg RelayServerMessage) (int, error) {
	if msg.Type != "FILE_CHUNK" {
		return 0, nil
	}
	decoded, err := base64.StdEncoding.DecodeString(msg.ChunkData)
	n := len(decoded)
	if err != nil {
		// Corrupt base64 is still forwarded (the receiver will reject it), but
		// count an approximation so the limit cannot be bypassed by garbage.
		n = len(msg.ChunkData) * 3 / 4
	}
	return n, t.add(msg.TransferID, n)
}

// TrackData handles protocol v2 data frames. Only the payload length counts
// toward the transfer limit, not the 36-byte header.
func (t *TransferTracker) TrackData(transferID string, payloadLen int) error {
	return t.add(transferID, payloadLen)
}

func (t *TransferTracker) add(transferID string, n int) error {
	if transferID == "" {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	tc, ok := t.transfers[transferID]
	if !ok {
		tc = &transferCount{}
		t.transfers[transferID] = tc
	}
	if tc.exceeded {
		return ErrTransferLimitExceeded
	}
	tc.bytes += int64(n)
	if tc.bytes > t.maxSize {
		tc.exceeded = true
		return ErrTransferLimitExceeded
	}
	return nil
}

// Exceeded reports whether this transfer is already blocked.
func (t *TransferTracker) Exceeded(transferID string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	tc, ok := t.transfers[transferID]
	return ok && tc.exceeded
}
