-- Authentication and audit (SPEC §12). v1 has a single admin user.
CREATE TABLE users (
    id            INTEGER PRIMARY KEY,
    username      TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,             -- argon2id PHC string
    created_at    TEXT NOT NULL,
    updated_at    TEXT NOT NULL
);

-- Sessions are looked up by the SHA-256 of the cookie token, so the
-- database never holds a usable session token.
CREATE TABLE sessions (
    token_hash   TEXT PRIMARY KEY,           -- hex SHA-256 of the cookie value
    user_id      INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    created_at   TEXT NOT NULL,
    last_seen_at TEXT NOT NULL
);
CREATE INDEX sessions_user ON sessions (user_id);

-- Login, logout, failed logins and every mutating API call.
CREATE TABLE audit_log (
    id         INTEGER PRIMARY KEY,
    time       TEXT NOT NULL,
    username   TEXT NOT NULL DEFAULT '',     -- '' when not logged in
    action     TEXT NOT NULL,                -- e.g. auth.login, container.create
    target     TEXT NOT NULL DEFAULT '',
    remote     TEXT NOT NULL DEFAULT '',
    request_id TEXT NOT NULL DEFAULT '',
    status     INTEGER NOT NULL              -- HTTP status of the response
);
CREATE INDEX audit_log_time ON audit_log (time DESC);
