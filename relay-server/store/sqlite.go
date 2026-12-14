package store

import (
	"context"
	"database/sql"
	"embed"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// SQLiteStore uses the pure-Go modernc SQLite driver so the container needs no
// cgo or system libsqlite.
type SQLiteStore struct {
	db *sql.DB
}

func OpenSQLite(path string) (*SQLiteStore, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("empty database path")
	}
	if path != ":memory:" && !strings.HasPrefix(path, "file:") {
		dir := filepath.Dir(path)
		if dir != "." && dir != "" {
			if err := os.MkdirAll(dir, 0o750); err != nil {
				return nil, fmt.Errorf("create database dir: %w", err)
			}
		}
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// SQLite is a single-writer database. A larger pool only produces
	// "database is locked" errors under concurrency.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	for _, pragma := range []string{
		`PRAGMA journal_mode=WAL`,
		`PRAGMA synchronous=NORMAL`,
		`PRAGMA busy_timeout=5000`,
	} {
		if _, err := db.Exec(pragma); err != nil {
			db.Close()
			return nil, fmt.Errorf("apply %s: %w", pragma, err)
		}
	}

	s := &SQLiteStore{db: db}
	if err := db.PingContext(context.Background()); err != nil {
		db.Close()
		return nil, fmt.Errorf("ping sqlite: %w", err)
	}
	if err := s.migrate(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *SQLiteStore) migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_version (version INTEGER NOT NULL)`); err != nil {
		return fmt.Errorf("create schema_version: %w", err)
	}
	var version int
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_version`).Scan(&version)
	if err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}

	entries, err := fs.ReadDir(migrationsFS, "migrations")
	if err != nil {
		return fmt.Errorf("read migrations: %w", err)
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)

	for i, name := range names {
		v := i + 1
		if v <= version {
			continue
		}
		body, err := migrationsFS.ReadFile("migrations/" + name)
		if err != nil {
			return fmt.Errorf("read migration %s: %w", name, err)
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin migration %s: %w", name, err)
		}
		if _, err := tx.ExecContext(ctx, string(body)); err != nil {
			tx.Rollback()
			return fmt.Errorf("apply migration %s: %w", name, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_version(version) VALUES (?)`, v); err != nil {
			tx.Rollback()
			return fmt.Errorf("record migration %s: %w", name, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit migration %s: %w", name, err)
		}
	}
	return nil
}

func (s *SQLiteStore) CreateTransfer(ctx context.Context, t Transfer) error {
	if t.Transport == "" {
		t.Transport = "relay"
	}
	if t.Status == "" {
		t.Status = "active"
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO transfers (
			id, room_code, file_name, file_size, mime_type, total_chunks,
			bytes_relayed, chunks_acked, transport, status, error,
			checksum_sha256, sender_ip_hash, started_at, finished_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			file_name=excluded.file_name,
			file_size=excluded.file_size,
			mime_type=excluded.mime_type,
			total_chunks=excluded.total_chunks,
			bytes_relayed=0,
			chunks_acked=0,
			status='active',
			error=NULL,
			checksum_sha256=NULL,
			started_at=excluded.started_at,
			finished_at=NULL`,
		t.ID, t.RoomCode, t.FileName, t.FileSize, t.MimeType, t.TotalChunks,
		t.BytesRelayed, t.ChunksAcked, t.Transport, t.Status, nullable(t.Error),
		nullable(t.ChecksumSHA256), nullable(t.SenderIPHash), t.StartedAt, nullableInt(t.FinishedAt),
	)
	if err != nil {
		return fmt.Errorf("create transfer: %w", err)
	}
	return nil
}

func (s *SQLiteStore) UpdateProgress(ctx context.Context, id string, bytesRelayed, chunksAcked int64) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE transfers SET bytes_relayed=?, chunks_acked=?
		WHERE id=? AND status='active'`, bytesRelayed, chunksAcked, id)
	if err != nil {
		return fmt.Errorf("update progress: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *SQLiteStore) FinishTransfer(ctx context.Context, id, status, errMsg, checksum string, finishedAt time.Time) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE transfers
		SET status=?, error=?, checksum_sha256=?, finished_at=?
		WHERE id=?`, status, nullable(errMsg), nullable(checksum), finishedAt.UnixMilli(), id)
	if err != nil {
		return fmt.Errorf("finish transfer: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *SQLiteStore) GetTransfer(ctx context.Context, id string) (Transfer, error) {
	row := s.db.QueryRowContext(ctx, selectTransferSQL+` WHERE id=?`, id)
	t, err := scanTransfer(row)
	if err != nil {
		return Transfer{}, err
	}
	return t, nil
}

func (s *SQLiteStore) ListTransfers(ctx context.Context, f ListFilter) (ListResult, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}

	var where []string
	var args []any
	if f.Status != "" {
		where = append(where, "status=?")
		args = append(args, f.Status)
	}
	if f.From != nil {
		where = append(where, "started_at>=?")
		args = append(args, f.From.UnixMilli())
	}
	if f.To != nil {
		where = append(where, "started_at<=?")
		args = append(args, f.To.UnixMilli())
	}
	if f.Cursor != "" {
		started, id, err := decodeCursor(f.Cursor)
		if err != nil {
			return ListResult{}, err
		}
		where = append(where, "(started_at < ? OR (started_at = ? AND id < ?))")
		args = append(args, started, started, id)
	}

	q := selectTransferSQL
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY started_at DESC, id DESC LIMIT ?"
	args = append(args, limit+1)

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return ListResult{}, fmt.Errorf("list transfers: %w", err)
	}
	defer rows.Close()

	// Start non-nil so an empty result serializes as [] rather than null.
	out := []Transfer{}
	for rows.Next() {
		t, err := scanTransfer(rows)
		if err != nil {
			return ListResult{}, err
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return ListResult{}, fmt.Errorf("iterate transfers: %w", err)
	}

	res := ListResult{Items: out}
	if len(out) > limit {
		res.Items = out[:limit]
		last := res.Items[len(res.Items)-1]
		res.NextCursor = encodeCursor(last.StartedAt, last.ID)
	}
	return res, nil
}

func (s *SQLiteStore) Summary(ctx context.Context, since time.Time) (Summary, error) {
	sum := Summary{FailureReasons: make(map[string]int)}
	from := since.UnixMilli()

	rows, err := s.db.QueryContext(ctx, `
		SELECT status, bytes_relayed, started_at, finished_at, COALESCE(error, '')
		FROM transfers WHERE started_at >= ?`, from)
	if err != nil {
		return sum, fmt.Errorf("summary rows: %w", err)
	}
	defer rows.Close()

	var durations []int64
	for rows.Next() {
		var status, errMsg string
		var bytes int64
		var started int64
		var finished sql.NullInt64
		if err := rows.Scan(&status, &bytes, &started, &finished, &errMsg); err != nil {
			return sum, fmt.Errorf("scan summary: %w", err)
		}
		sum.Count++
		sum.BytesTotal += bytes
		switch status {
		case "complete":
			sum.Completed++
		case "failed", "aborted":
			sum.Failed++
			if errMsg == "" {
				errMsg = status
			}
			sum.FailureReasons[errMsg]++
		case "active":
			sum.Active++
		}
		if finished.Valid && finished.Int64 >= started {
			durations = append(durations, finished.Int64-started)
		}
	}
	if err := rows.Err(); err != nil {
		return sum, fmt.Errorf("iterate summary: %w", err)
	}
	if len(durations) > 0 {
		sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
		sum.P50DurationMs = percentile(durations, 0.50)
		sum.P95DurationMs = percentile(durations, 0.95)
	}
	return sum, nil
}

func (s *SQLiteStore) Ping(ctx context.Context) error {
	return s.db.PingContext(ctx)
}

func (s *SQLiteStore) Close() error { return s.db.Close() }

const selectTransferSQL = `
	SELECT id, room_code, file_name, file_size, mime_type, total_chunks,
	       bytes_relayed, chunks_acked, transport, status,
	       COALESCE(error, ''), COALESCE(checksum_sha256, ''),
	       COALESCE(sender_ip_hash, ''), started_at, finished_at
	FROM transfers`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanTransfer(r rowScanner) (Transfer, error) {
	var t Transfer
	var finished sql.NullInt64
	err := r.Scan(
		&t.ID, &t.RoomCode, &t.FileName, &t.FileSize, &t.MimeType, &t.TotalChunks,
		&t.BytesRelayed, &t.ChunksAcked, &t.Transport, &t.Status,
		&t.Error, &t.ChecksumSHA256, &t.SenderIPHash, &t.StartedAt, &finished,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Transfer{}, err
		}
		return Transfer{}, fmt.Errorf("scan transfer: %w", err)
	}
	if finished.Valid {
		v := finished.Int64
		t.FinishedAt = &v
	}
	return t, nil
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullableInt(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}

func encodeCursor(startedAt int64, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(startedAt, 10) + ":" + id))
}

func decodeCursor(cursor string) (int64, string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return 0, "", fmt.Errorf("invalid cursor: %w", err)
	}
	parts := strings.SplitN(string(raw), ":", 2)
	if len(parts) != 2 {
		return 0, "", errors.New("invalid cursor")
	}
	started, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return 0, "", errors.New("invalid cursor")
	}
	return started, parts[1], nil
}

func percentile(sorted []int64, p float64) int64 {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(float64(len(sorted)-1) * p)
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}
