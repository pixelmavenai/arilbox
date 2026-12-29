-- API tokens (SPEC §12): sent as "Authorization: Bearer arb_…". Only the
-- SHA-256 of a token is stored; the token itself is shown once.
CREATE TABLE api_tokens (
    id           INTEGER PRIMARY KEY,
    user_id      INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    name         TEXT NOT NULL,
    token_hash   TEXT NOT NULL UNIQUE,     -- hex SHA-256 of the token
    created_at   TEXT NOT NULL,
    expires_at   TEXT,                     -- NULL: never expires
    last_used_at TEXT,                     -- NULL: never used
    UNIQUE (user_id, name)
);

-- The token that made an API call ('' for a browser session).
ALTER TABLE audit_log ADD COLUMN token TEXT NOT NULL DEFAULT '';
