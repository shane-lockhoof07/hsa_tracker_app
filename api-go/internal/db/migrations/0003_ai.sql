-- AI settings in the database, so an admin changes providers, models and
-- limits in the UI. Keys are stored encrypted (internal/crypto); only their
-- last four characters are ever shown back.

CREATE TABLE ai_providers (
    id                  INTEGER PRIMARY KEY,
    name                TEXT NOT NULL UNIQUE CHECK (length(name) BETWEEN 1 AND 64),
    kind                TEXT NOT NULL CHECK (kind IN ('anthropic', 'openai_compatible', 'tesseract')),
    base_url            TEXT,
    api_key_ciphertext  TEXT,
    key_last4           TEXT,
    created_by          TEXT REFERENCES users(id) ON DELETE SET NULL,
    created_at          TEXT NOT NULL,
    updated_at          TEXT NOT NULL
);

-- How one AI task runs. No row = environment / built-in defaults.
-- fallback: NULL/'default' = Anthropic picks by refusal category, 'off',
-- or a model id.
CREATE TABLE ai_routes (
    route              TEXT PRIMARY KEY,
    policy             TEXT NOT NULL CHECK (policy IN ('fast_then_refine', 'strong_only', 'fast_only')),
    fast_provider_id   INTEGER REFERENCES ai_providers(id) ON DELETE SET NULL,
    fast_model         TEXT,
    fast_effort        TEXT,
    fast_fallback      TEXT,
    strong_provider_id INTEGER REFERENCES ai_providers(id) ON DELETE SET NULL,
    strong_model       TEXT,
    strong_effort      TEXT,
    strong_fallback    TEXT,
    updated_by         TEXT REFERENCES users(id) ON DELETE SET NULL,
    updated_at         TEXT NOT NULL
);

-- One row per model call: what it cost, how long it took, whether it worked.
-- Cost is in micro-dollars (integer) so sums are exact.
CREATE TABLE ai_calls (
    id             INTEGER PRIMARY KEY,
    at             TEXT NOT NULL,
    user_id        TEXT REFERENCES users(id) ON DELETE SET NULL,
    account_id     INTEGER REFERENCES accounts(id) ON DELETE SET NULL,
    route          TEXT NOT NULL,
    tier           TEXT NOT NULL CHECK (tier IN ('fast', 'strong')),
    provider_id    INTEGER REFERENCES ai_providers(id) ON DELETE SET NULL,
    provider_kind  TEXT NOT NULL,
    model          TEXT NOT NULL,
    receipt_id     INTEGER,
    job_id         INTEGER,
    ok             INTEGER NOT NULL CHECK (ok IN (0, 1)),
    error_class    TEXT,
    input_tokens   INTEGER NOT NULL DEFAULT 0,
    output_tokens  INTEGER NOT NULL DEFAULT 0,
    cost_micros    INTEGER NOT NULL DEFAULT 0,
    latency_ms     INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX idx_ai_calls_user_at ON ai_calls(user_id, at);
CREATE INDEX idx_ai_calls_at ON ai_calls(at);

-- A per-user monthly spend cap that overrides the default.
CREATE TABLE user_limits (
    user_id        TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    monthly_cents  INTEGER NOT NULL CHECK (monthly_cents >= 0)
);

-- Small key/value settings changed at runtime (default limit, schedule).
CREATE TABLE app_settings (
    key    TEXT PRIMARY KEY,
    value  TEXT NOT NULL
);
