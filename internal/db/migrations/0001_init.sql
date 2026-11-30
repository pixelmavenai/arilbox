-- Jobs (SPEC §8). Timestamps are RFC 3339 UTC text.
CREATE TABLE jobs (
    id          TEXT PRIMARY KEY,           -- UUIDv7
    kind        TEXT NOT NULL,
    target      TEXT NOT NULL,
    status      TEXT NOT NULL,              -- queued|running|succeeded|failed|cancelled
    steps       TEXT NOT NULL,              -- JSON array of step states
    error_code  TEXT NOT NULL DEFAULT '',
    error_step  TEXT NOT NULL DEFAULT '',
    error       TEXT NOT NULL DEFAULT '',
    created_at  TEXT NOT NULL,
    started_at  TEXT,
    finished_at TEXT
);
CREATE INDEX jobs_created_at ON jobs (created_at DESC);
CREATE INDEX jobs_status ON jobs (status);

-- Every progress event, numbered per job, so SSE clients can resume.
CREATE TABLE job_events (
    job_id  TEXT NOT NULL REFERENCES jobs (id) ON DELETE CASCADE,
    seq     INTEGER NOT NULL,
    type    TEXT NOT NULL,                  -- step_started|log|step_finished|job_finished
    data    TEXT NOT NULL,                  -- JSON
    time    TEXT NOT NULL,
    PRIMARY KEY (job_id, seq)
);

-- Containers managed by Arilbox. Runtime state comes from LXC; this holds
-- what LXC does not know. Containers not listed here are never shown or touched.
CREATE TABLE containers (
    name        TEXT PRIMARY KEY,
    storage     TEXT NOT NULL,
    template    TEXT NOT NULL,              -- "distro/release"
    limits      TEXT NOT NULL,              -- JSON
    bridge      TEXT NOT NULL,
    gpu         INTEGER NOT NULL DEFAULT 0,
    nesting     INTEGER NOT NULL DEFAULT 0,
    autostart   INTEGER NOT NULL DEFAULT 0,
    app_id      TEXT NOT NULL DEFAULT '',
    description TEXT NOT NULL DEFAULT '',
    created_at  TEXT NOT NULL
);
