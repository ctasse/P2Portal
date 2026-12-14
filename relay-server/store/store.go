package store

import (
	"context"
	"time"
)

// Transfer is the persisted transport-history record.
type Transfer struct {
	ID             string `json:"id"`
	RoomCode       string `json:"roomCode"`
	FileName       string `json:"fileName"`
	FileSize       int64  `json:"fileSize"`
	MimeType       string `json:"mimeType"`
	TotalChunks    int64  `json:"totalChunks"`
	BytesRelayed   int64  `json:"bytesRelayed"`
	ChunksAcked    int64  `json:"chunksAcked"`
	Transport      string `json:"transport"`
	Status         string `json:"status"`
	Error          string `json:"error,omitempty"`
	ChecksumSHA256 string `json:"checksumSha256,omitempty"`
	SenderIPHash   string `json:"senderIpHash,omitempty"`
	StartedAt      int64  `json:"startedAt"`
	FinishedAt     *int64 `json:"finishedAt,omitempty"`
}

type ListFilter struct {
	Status string
	From   *time.Time
	To     *time.Time
	Limit  int
	Cursor string
}

type ListResult struct {
	Items      []Transfer `json:"items"`
	NextCursor string     `json:"nextCursor,omitempty"`
}

type Summary struct {
	Count          int            `json:"count"`
	Completed      int            `json:"completed"`
	Failed         int            `json:"failed"`
	Active         int            `json:"active"`
	BytesTotal     int64          `json:"bytesTotal"`
	P50DurationMs  int64          `json:"p50DurationMs"`
	P95DurationMs  int64          `json:"p95DurationMs"`
	FailureReasons map[string]int `json:"failureReasons"`
}

// Store is deliberately small; SQLite is the only implementation in this
// plan, but the interface leaves room for a Postgres driver later.
type Store interface {
	CreateTransfer(ctx context.Context, t Transfer) error
	UpdateProgress(ctx context.Context, id string, bytesRelayed, chunksAcked int64) error
	FinishTransfer(ctx context.Context, id, status, errMsg, checksum string, finishedAt time.Time) error
	GetTransfer(ctx context.Context, id string) (Transfer, error)
	ListTransfers(ctx context.Context, f ListFilter) (ListResult, error)
	Summary(ctx context.Context, since time.Time) (Summary, error)
	Ping(ctx context.Context) error
	Close() error
}
