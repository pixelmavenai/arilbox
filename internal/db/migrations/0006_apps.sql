-- Installed apps (SPEC §11). One row per app container; the row goes with
-- the container record. manifest is the manifest the app was installed or
-- last updated with (JSON); settings maps keys to values, with secret
-- values sealed (AES-256-GCM, never returned by the API).
CREATE TABLE apps (
    name         TEXT PRIMARY KEY REFERENCES containers (name) ON DELETE CASCADE,
    app_id       TEXT NOT NULL,
    version      TEXT NOT NULL,
    manifest     TEXT NOT NULL,
    settings     TEXT NOT NULL DEFAULT '{}',
    url          TEXT NOT NULL DEFAULT '',
    installed_at TEXT NOT NULL,
    updated_at   TEXT NOT NULL
);
