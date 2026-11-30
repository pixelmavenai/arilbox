-- GPU indices a container may use (SPEC §10): JSON array of integers;
-- empty means all GPUs. Only meaningful when gpu = 1.
ALTER TABLE containers ADD COLUMN gpus TEXT NOT NULL DEFAULT '[]';
