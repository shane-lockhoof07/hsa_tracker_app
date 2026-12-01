-- Fast now, refined overnight; every reading kept; what people say about
-- readings kept as training labels.

-- A persistent job queue, run inside the API process (one replica).
CREATE TABLE jobs (
    id            INTEGER PRIMARY KEY,
    kind          TEXT NOT NULL,
    payload       TEXT NOT NULL DEFAULT '{}',
    user_id       TEXT REFERENCES users(id) ON DELETE SET NULL,
    account_id    INTEGER REFERENCES accounts(id) ON DELETE CASCADE,
    status        TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'running', 'done', 'failed')),
    attempts      INTEGER NOT NULL DEFAULT 0,
    not_before    TEXT NOT NULL,
    deadline      TEXT NOT NULL,
    locked_until  TEXT,
    last_error    TEXT,
    created_at    TEXT NOT NULL,
    started_at    TEXT,
    finished_at   TEXT
);
CREATE INDEX idx_jobs_runnable ON jobs(status, not_before, deadline);

-- Every reading of a receipt, in order. version 1 is the fast reading at
-- upload; later versions come from the overnight pass. Nothing is
-- overwritten, so readings can be compared and models evaluated later.
CREATE TABLE extractions (
    id              INTEGER PRIMARY KEY,
    receipt_id      INTEGER NOT NULL REFERENCES receipts(id) ON DELETE CASCADE,
    version         INTEGER NOT NULL,
    tier            TEXT NOT NULL,
    provider_kind   TEXT NOT NULL,
    model           TEXT NOT NULL,
    prompt_version  TEXT NOT NULL DEFAULT '',
    result          TEXT NOT NULL,          -- vendor, date, amount, status, line items, confidence
    cost_micros     INTEGER NOT NULL DEFAULT 0,
    job_id          INTEGER REFERENCES jobs(id) ON DELETE SET NULL,
    created_at      TEXT NOT NULL,
    UNIQUE (receipt_id, version)
);

-- Review state. locked_at: a person confirmed or edited it, so the
-- overnight pass may only *suggest* changes. suggestion: what it would
-- change. review_reason: why the receipt is flagged.
ALTER TABLE receipts ADD COLUMN needs_review INTEGER NOT NULL DEFAULT 0 CHECK (needs_review IN (0, 1));
ALTER TABLE receipts ADD COLUMN review_reason TEXT;
ALTER TABLE receipts ADD COLUMN locked_at TEXT;
ALTER TABLE receipts ADD COLUMN suggestion TEXT;
ALTER TABLE receipts ADD COLUMN extraction_id INTEGER REFERENCES extractions(id) ON DELETE SET NULL;
ALTER TABLE receipts ADD COLUMN confidence REAL;

-- Receipts that existed before this were checked by a person long ago:
-- treat them as confirmed so no overnight pass rewrites them.
UPDATE receipts SET locked_at = created_at;

-- What a person said about a reading: the training data.
--   confirmed      the reading (or this item) was right
--   corrected      a field was wrong; before/after hold the change
--   false_positive an item the model called qualified that isn't
--   false_negative an item the model called not qualified that is
CREATE TABLE labels (
    id             INTEGER PRIMARY KEY,
    receipt_id     INTEGER NOT NULL REFERENCES receipts(id) ON DELETE CASCADE,
    extraction_id  INTEGER REFERENCES extractions(id) ON DELETE SET NULL,
    item_index     INTEGER,
    kind           TEXT NOT NULL CHECK (kind IN ('confirmed', 'corrected', 'false_positive', 'false_negative')),
    field          TEXT,
    before         TEXT,
    after          TEXT,
    by_user        TEXT REFERENCES users(id) ON DELETE SET NULL,
    at             TEXT NOT NULL
);
CREATE INDEX idx_labels_receipt ON labels(receipt_id);
