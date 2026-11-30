-- Data volumes of a container (SPEC §6.3): JSON array of
-- {"name", "size_gb", "path"}. Usage comes from ZFS at read time.
ALTER TABLE containers ADD COLUMN volumes TEXT NOT NULL DEFAULT '[]';
