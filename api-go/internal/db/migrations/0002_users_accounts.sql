-- Users, sessions, HSA accounts with members, and an append-only audit log.
--
-- Every existing receipt moves into one account, "Household HSA", owned by a
-- placeholder admin with no password. `hsa-api create-admin` turns that
-- placeholder into a real person (it claims the library); until then nobody
-- can sign in as it.

CREATE TABLE users (
    id             TEXT PRIMARY KEY,
    username       TEXT NOT NULL UNIQUE COLLATE NOCASE,
    display_name   TEXT NOT NULL,
    password_hash  TEXT,
    role           TEXT NOT NULL CHECK (role IN ('admin', 'member')),
    is_active      INTEGER NOT NULL DEFAULT 1 CHECK (is_active IN (0, 1)),
    created_at     TEXT NOT NULL,
    last_login_at  TEXT,
    oidc_sub       TEXT UNIQUE  -- reserved for single sign-on
);

-- The session id is the SHA-256 of the token in the cookie, so a copy of
-- the database does not contain live sessions.
CREATE TABLE sessions (
    id            TEXT PRIMARY KEY,
    user_id       TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at    TEXT NOT NULL,
    expires_at    TEXT NOT NULL,
    last_seen_at  TEXT NOT NULL,
    user_agent    TEXT NOT NULL DEFAULT ''
);
CREATE INDEX idx_sessions_user ON sessions(user_id);

CREATE TABLE accounts (
    id          INTEGER PRIMARY KEY,
    name        TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 80),
    created_by  TEXT REFERENCES users(id) ON DELETE SET NULL,
    created_at  TEXT NOT NULL
);

-- owner: everything, including members; contributor: upload, edit, mark
-- used, delete; viewer: read only.
CREATE TABLE account_members (
    account_id  INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    user_id     TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    role        TEXT NOT NULL CHECK (role IN ('owner', 'contributor', 'viewer')),
    added_at    TEXT NOT NULL,
    PRIMARY KEY (account_id, user_id)
);
CREATE INDEX idx_members_user ON account_members(user_id);

CREATE TABLE audit_log (
    id           INTEGER PRIMARY KEY,
    at           TEXT NOT NULL,
    actor_id     TEXT,
    action       TEXT NOT NULL,
    target_type  TEXT,
    target_id    TEXT,
    ip           TEXT,
    detail       TEXT NOT NULL DEFAULT '{}'
);
CREATE INDEX idx_audit_at ON audit_log(at);
CREATE TRIGGER audit_log_no_update BEFORE UPDATE ON audit_log
    BEGIN SELECT RAISE(ABORT, 'audit_log is append-only'); END;
CREATE TRIGGER audit_log_no_delete BEFORE DELETE ON audit_log
    BEGIN SELECT RAISE(ABORT, 'audit_log is append-only'); END;

-- The placeholder owner of the existing receipts.
INSERT INTO users (id, username, display_name, password_hash, role, is_active, created_at)
VALUES ('00000000000000000000000000000001', '__unclaimed__', 'Unclaimed admin', NULL, 'admin', 0,
        strftime('%Y-%m-%dT%H:%M:%SZ', 'now'));

-- Only when there is something to put in it: a fresh install starts empty.
INSERT INTO accounts (id, name, created_by, created_at)
SELECT 1, 'Household HSA', '00000000000000000000000000000001', strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
WHERE EXISTS (SELECT 1 FROM receipts);
INSERT INTO account_members (account_id, user_id, role, added_at)
SELECT 1, '00000000000000000000000000000001', 'owner', strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
WHERE EXISTS (SELECT 1 FROM accounts WHERE id = 1);

-- Receipts now belong to an account; uploaded_by records who added them.
CREATE TABLE receipts_new (
    id            INTEGER PRIMARY KEY,
    account_id    INTEGER NOT NULL REFERENCES accounts(id) ON DELETE RESTRICT,
    uploaded_by   TEXT REFERENCES users(id) ON DELETE SET NULL,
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
INSERT INTO receipts_new (id, account_id, uploaded_by, vendor, total_cents, date, hsa_status,
    image_path, image_hash, raw_text, used, used_date, use_reason, created_at, deleted_at)
SELECT id, 1, '00000000000000000000000000000001', vendor, total_cents, date, hsa_status,
    image_path, image_hash, raw_text, used, used_date, use_reason, created_at, deleted_at
FROM receipts;
DROP TABLE receipts;
ALTER TABLE receipts_new RENAME TO receipts;
CREATE INDEX idx_receipts_account_live ON receipts(account_id, date) WHERE deleted_at IS NULL;
CREATE INDEX idx_receipts_image_hash ON receipts(account_id, image_hash) WHERE deleted_at IS NULL;
CREATE INDEX idx_receipts_dupe ON receipts(account_id, vendor, total_cents, date) WHERE deleted_at IS NULL;
