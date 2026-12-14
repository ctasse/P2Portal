CREATE TABLE IF NOT EXISTS schema_version (
    version INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS transfers (
    id              TEXT PRIMARY KEY,
    room_code       TEXT NOT NULL,
    file_name       TEXT NOT NULL,
    file_size       INTEGER NOT NULL,
    mime_type       TEXT NOT NULL DEFAULT '',
    total_chunks    INTEGER NOT NULL,
    bytes_relayed   INTEGER NOT NULL DEFAULT 0,
    chunks_acked    INTEGER NOT NULL DEFAULT 0,
    transport       TEXT NOT NULL,
    status          TEXT NOT NULL,
    error           TEXT,
    checksum_sha256 TEXT,
    sender_ip_hash  TEXT,
    started_at      INTEGER NOT NULL,
    finished_at     INTEGER
);
CREATE INDEX IF NOT EXISTS idx_transfers_started ON transfers(started_at DESC);
CREATE INDEX IF NOT EXISTS idx_transfers_status  ON transfers(status, started_at DESC);
