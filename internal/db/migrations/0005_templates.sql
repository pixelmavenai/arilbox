-- Templates built by the daemon (SPEC §5.5): a sealed ZFS snapshot
-- <pool>/templates/<name>@<version> plus the distro config lines replayed
-- into containers cloned from it. state is 'building' while the builder
-- container exists, 'ready' once sealed.
CREATE TABLE templates (
    name       TEXT PRIMARY KEY,
    pool       TEXT NOT NULL,
    version    TEXT NOT NULL,
    state      TEXT NOT NULL CHECK (state IN ('building', 'ready')),
    builder    TEXT NOT NULL,
    distro     TEXT NOT NULL DEFAULT '{}',
    updated_at TEXT NOT NULL
);
