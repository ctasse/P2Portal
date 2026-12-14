package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"p2portal/relay-server/store"
)

var (
	ErrResumeTokenInvalid = errors.New("resume token invalid")
	ErrResumeNotFound     = errors.New("transfer not found")
	ErrResumeRoomMismatch = errors.New("resume token room mismatch")
)

const maxResumeChunks = 1_000_000

// TransferState is the relay's in-memory knowledge of an in-flight transfer.
// It never contains file bytes: only the ACK bitmap and metadata.
type TransferState struct {
	ID           string
	IDBytes      [16]byte
	Room         string
	FileName     string
	MimeType     string
	FileSize     int64
	Total        uint32
	Acks         *Bitmap
	Token        string
	TokenExpiry  time.Time
	CreatedAt    time.Time
	UpdatedAt    time.Time
	SenderIPHash string
	BytesRelayed int64
}

type resumeTokenPayload struct {
	Transfer string `json:"transfer"`
	Room     string `json:"room"`
	Exp      int64  `json:"exp"`
}

// ResumeManager owns per-transfer resume state. ACKs from the receiver are the
// sole authority for the bitmap; the relay stores no chunks.
type ResumeManager struct {
	mu      sync.Mutex
	states  map[string]*TransferState
	secret  []byte
	ttl     time.Duration
	store   store.Store
	logger  *slog.Logger
	metrics *Metrics
	now     func() time.Time
}

func NewResumeManager(secret []byte, ttl time.Duration, st store.Store, logger *slog.Logger, metrics *Metrics) *ResumeManager {
	if logger == nil {
		logger = slog.Default()
	}
	return &ResumeManager{
		states:  make(map[string]*TransferState),
		secret:  append([]byte(nil), secret...),
		ttl:     ttl,
		store:   st,
		logger:  logger,
		metrics: metrics,
		now:     time.Now,
	}
}

// Create registers a transfer from FILE_INFO and returns the resume token that
// the server injects into the forwarded control message.
func (m *ResumeManager) Create(room, idStr, fileName, mimeType string, fileSize int64, total int64, ipHash string) (*TransferState, error) {
	idBytes, err := ParseUUID(idStr)
	if err != nil {
		return nil, err
	}
	// Canonical lowercase form matches the bytes parsed from binary frames.
	idStr = UUIDString(idBytes)
	if total <= 0 || total > maxResumeChunks {
		return nil, errors.New("totalChunks out of range")
	}
	if fileSize <= 0 {
		return nil, errors.New("fileSize out of range")
	}

	now := m.now()
	// The token must outlive a long-running transfer; the state itself is
	// reclaimed by inactivity TTL, not by token expiry.
	exp := now.Add(24 * time.Hour)
	payload, _ := json.Marshal(resumeTokenPayload{Transfer: idStr, Room: room, Exp: exp.Unix()})
	token := signPayload(m.secret, payload)

	st := &TransferState{
		ID:           idStr,
		IDBytes:      idBytes,
		Room:         room,
		FileName:     fileName,
		MimeType:     mimeType,
		FileSize:     fileSize,
		Total:        uint32(total),
		Acks:         NewBitmap(uint32(total)),
		Token:        token,
		TokenExpiry:  exp,
		CreatedAt:    now,
		UpdatedAt:    now,
		SenderIPHash: ipHash,
	}

	m.mu.Lock()
	m.states[idStr] = st
	m.mu.Unlock()

	if m.store != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		err := m.store.CreateTransfer(ctx, store.Transfer{
			ID:           idStr,
			RoomCode:     room,
			FileName:     fileName,
			FileSize:     fileSize,
			MimeType:     mimeType,
			TotalChunks:  total,
			Transport:    "relay",
			Status:       "active",
			SenderIPHash: ipHash,
			StartedAt:    now.UnixMilli(),
		})
		if err != nil {
			m.logger.Error("store transfer start failed", "transfer_id", idStr, "room", room, "error", err)
		}
	}
	return st, nil
}

// AddBytes accumulates payload bytes seen by the relay for a transfer.
func (m *ResumeManager) AddBytes(id string, n int) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.states[id]
	if !ok {
		return 0
	}
	st.BytesRelayed += int64(n)
	st.UpdatedAt = m.now()
	return st.BytesRelayed
}

// AckThrough marks every chunk up to and including through as ACKed.
func (m *ResumeManager) AckThrough(id string, through int64) (acked int, bytesRelayed int64, complete bool, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, exists := m.states[id]
	if !exists {
		return 0, 0, false, false
	}
	if through < 0 {
		through = 0
	}
	if uint64(through) >= uint64(st.Total) {
		through = int64(st.Total) - 1
	}
	st.Acks.SetRange(uint32(through))
	st.UpdatedAt = m.now()
	acked = st.Acks.Count()
	bytesRelayed = st.BytesRelayed
	complete = acked == int(st.Total)

	if m.store != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := m.store.UpdateProgress(ctx, id, bytesRelayed, int64(acked)); err != nil {
			m.logger.Error("store transfer progress failed", "transfer_id", id, "error", err)
		}
	}
	return acked, bytesRelayed, complete, true
}

// Touch refreshes the TTL after data-frame activity.
func (m *ResumeManager) Touch(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if st, ok := m.states[id]; ok {
		st.UpdatedAt = m.now()
	}
}

// ResumeInfo returns the bitmap the receiver (and sender) need to continue.
func (m *ResumeManager) ResumeInfo(id string) (have string, total uint32, expiresAt int64, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, exists := m.states[id]
	if !exists {
		return "", 0, 0, false
	}
	st.UpdatedAt = m.now()
	return st.Acks.Base64(), st.Total, st.TokenExpiry.Unix(), true
}

// ValidateResumeToken binds a token to both transfer and room.
func (m *ResumeManager) ValidateResumeToken(token, id, room string) error {
	payload, err := verifyPayload(m.secret, token)
	if err != nil {
		return ErrResumeTokenInvalid
	}
	var p resumeTokenPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return ErrResumeTokenInvalid
	}
	if p.Exp <= m.now().Unix() {
		return ErrResumeTokenInvalid
	}
	if p.Transfer != id {
		return ErrResumeTokenInvalid
	}
	if p.Room != room {
		return ErrResumeRoomMismatch
	}
	return nil
}

// Complete finalises a successful transfer and releases state.
func (m *ResumeManager) Complete(id string) {
	m.finish(id, "complete", "")
}

// Fail finalises a failed transfer and releases state.
func (m *ResumeManager) Fail(id, reason string) {
	if reason == "" {
		reason = "failed"
	}
	m.finish(id, "failed", reason)
}

func (m *ResumeManager) finish(id, status, errMsg string) {
	m.mu.Lock()
	st, ok := m.states[id]
	if !ok {
		m.mu.Unlock()
		return
	}
	delete(m.states, id)
	m.mu.Unlock()

	now := m.now()
	if m.store != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := m.store.FinishTransfer(ctx, id, status, errMsg, "", now); err != nil {
			m.logger.Error("store transfer finish failed", "transfer_id", id, "status", status, "error", err)
		}
	}
	if status == "complete" {
		if m.metrics != nil {
			m.metrics.TransferDuration.Observe(now.Sub(st.CreatedAt).Seconds())
			m.metrics.TransferSize.Observe(float64(st.FileSize))
		}
		m.logger.Info("transfer complete",
			"transfer_id", id,
			"room", st.Room,
			"bytes", st.BytesRelayed,
			"chunks_acked", st.Acks.Count(),
			"total_chunks", st.Total,
			"duration_ms", now.Sub(st.CreatedAt).Milliseconds(),
		)
	}
}

// Cleanup removes expired resume state and marks it aborted in storage.
func (m *ResumeManager) Cleanup(now time.Time) int {
	var expired []*TransferState
	m.mu.Lock()
	for id, st := range m.states {
		if now.Sub(st.UpdatedAt) > m.ttl {
			expired = append(expired, st)
			delete(m.states, id)
		}
	}
	m.mu.Unlock()

	for _, st := range expired {
		if m.store != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			err := m.store.FinishTransfer(ctx, st.ID, "aborted", "resume state expired", "", now)
			cancel()
			if err != nil {
				m.logger.Error("store transfer abort failed", "transfer_id", st.ID, "error", err)
			}
		}
		m.logger.Info("transfer resume state expired", "transfer_id", st.ID, "room", st.Room)
	}
	return len(expired)
}

func (m *ResumeManager) Count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.states)
}
