-- Metrics history for the graphs (SPEC §17): one sample a minute, kept 24 h.
-- time is Unix seconds (integer, for bucketing in queries).
CREATE TABLE metrics_host (
    time                   INTEGER PRIMARY KEY,
    cpu_percent            REAL    NOT NULL,   -- busy share of all CPUs over the minute, 0-100
    memory_used_bytes      INTEGER NOT NULL,   -- MemTotal - MemAvailable
    memory_total_bytes     INTEGER NOT NULL,
    load1                  REAL    NOT NULL,
    gpu_percent            REAL,               -- mean utilization of all GPUs; NULL without GPU
    gpu_memory_used_bytes  INTEGER,            -- sum over all GPUs
    gpu_memory_total_bytes INTEGER
);

CREATE TABLE metrics_container (
    name         TEXT    NOT NULL,
    time         INTEGER NOT NULL,
    cpu_cores    REAL    NOT NULL,             -- CPU time used per second over the minute (1.0 = one core busy)
    memory_bytes INTEGER NOT NULL,             -- memory.current
    PRIMARY KEY (name, time)
) WITHOUT ROWID;
CREATE INDEX metrics_container_time ON metrics_container (time);
