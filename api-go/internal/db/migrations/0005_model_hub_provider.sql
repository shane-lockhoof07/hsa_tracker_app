-- model-hub (the home GPU queue) as a provider kind.
--
-- SQLite can't change a CHECK in place, so ai_providers is rebuilt. Foreign
-- keys are on during migrations, and dropping the table would set every
-- route's and call's provider_id to NULL (ON DELETE SET NULL): those are
-- saved first and put back. Ids are copied as they are.

CREATE TEMP TABLE keep_route_providers AS
    SELECT route, fast_provider_id, strong_provider_id FROM ai_routes;
CREATE TEMP TABLE keep_call_providers AS
    SELECT id, provider_id FROM ai_calls WHERE provider_id IS NOT NULL;

CREATE TABLE ai_providers_new (
    id                  INTEGER PRIMARY KEY,
    name                TEXT NOT NULL UNIQUE CHECK (length(name) BETWEEN 1 AND 64),
    kind                TEXT NOT NULL CHECK (kind IN ('anthropic', 'openai_compatible', 'model_hub', 'tesseract')),
    base_url            TEXT,
    api_key_ciphertext  TEXT,
    key_last4           TEXT,
    created_by          TEXT REFERENCES users(id) ON DELETE SET NULL,
    created_at          TEXT NOT NULL,
    updated_at          TEXT NOT NULL
);
INSERT INTO ai_providers_new (id, name, kind, base_url, api_key_ciphertext, key_last4, created_by, created_at, updated_at)
    SELECT id, name, kind, base_url, api_key_ciphertext, key_last4, created_by, created_at, updated_at FROM ai_providers;
DROP TABLE ai_providers;
ALTER TABLE ai_providers_new RENAME TO ai_providers;

UPDATE ai_routes SET
    fast_provider_id = (SELECT k.fast_provider_id FROM keep_route_providers k WHERE k.route = ai_routes.route),
    strong_provider_id = (SELECT k.strong_provider_id FROM keep_route_providers k WHERE k.route = ai_routes.route);
UPDATE ai_calls SET provider_id = (SELECT k.provider_id FROM keep_call_providers k WHERE k.id = ai_calls.id)
    WHERE id IN (SELECT id FROM keep_call_providers);

DROP TABLE keep_route_providers;
DROP TABLE keep_call_providers;
