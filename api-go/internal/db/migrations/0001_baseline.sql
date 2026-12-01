-- The SQLite twin of the Postgres-era schema (its migrations 001-004), with
-- two deliberate changes the one-off copy performs:
--   * money is INTEGER cents, never floating point;
--   * image_path is relative to the receipt root ("unused/2026/x.jpg"), so the
--     database never holds a host path and every file access is joined to the
--     root and checked (internal/files).
-- Dates are ISO-8601 text: date as YYYY-MM-DD, timestamps as RFC 3339 UTC.

CREATE TABLE receipts (
    id            INTEGER PRIMARY KEY,
    user_id       TEXT    NOT NULL,
    vendor        TEXT    NOT NULL DEFAULT '',
    total_cents   INTEGER NOT NULL CHECK (total_cents >= 0),
    date          TEXT    NOT NULL CHECK (date GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
    hsa_status    TEXT    NOT NULL CHECK (hsa_status IN ('Yes', 'No', 'Partially')),
    image_path    TEXT    NOT NULL DEFAULT '',
    image_hash    TEXT    NOT NULL DEFAULT '',
    raw_text      TEXT    NOT NULL DEFAULT '',
    used          INTEGER NOT NULL DEFAULT 0 CHECK (used IN (0, 1)),
    used_date     TEXT,
    use_reason    TEXT,
    created_at    TEXT    NOT NULL,
    deleted_at    TEXT
);

-- hsa_qualified is derived (status Yes or Partially) rather than stored, so it
-- can never disagree with hsa_status as it could in Postgres.

CREATE INDEX idx_receipts_user_live ON receipts(user_id, date) WHERE deleted_at IS NULL;
CREATE INDEX idx_receipts_image_hash ON receipts(image_hash) WHERE deleted_at IS NULL;
CREATE INDEX idx_receipts_dupe ON receipts(vendor, total_cents, date) WHERE deleted_at IS NULL;
