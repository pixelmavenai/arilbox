-- TOTP two-factor authentication (SPEC §12). Secrets are sealed with
-- <data_dir>/secret.key (never stored in the clear).
ALTER TABLE users ADD COLUMN totp_secret TEXT;      -- NULL: 2FA off
ALTER TABLE users ADD COLUMN totp_pending TEXT;     -- secret during setup, until a code confirms it
ALTER TABLE users ADD COLUMN totp_last_step INTEGER NOT NULL DEFAULT 0; -- last accepted time step (no replays)

-- One-time recovery codes; only their SHA-256 is stored.
CREATE TABLE recovery_codes (
    id        INTEGER PRIMARY KEY,
    user_id   INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    code_hash TEXT NOT NULL,
    used_at   TEXT                                  -- NULL: unused
);
CREATE INDEX recovery_codes_user ON recovery_codes (user_id);
