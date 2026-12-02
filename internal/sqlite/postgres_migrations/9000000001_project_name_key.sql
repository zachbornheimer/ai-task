-- PostgreSQL's counterpart of SQLite migration 0026_project_name_key.sql:
-- a stored NameKey plus a partial unique index, so two concurrent
-- AddProject callers cannot both insert a rootless project of the same
-- name (the read-then-insert race the live board's duplicate rows carry).
--
-- Every statement is idempotent: a database created from postgres_schema.sql
-- already has the column and index, and concurrent migration appliers are
-- serialized by the advisory lock migratePostgres takes, so a second
-- applier re-reads the ledger and skips.
ALTER TABLE projects ADD COLUMN IF NOT EXISTS name_key TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX IF NOT EXISTS projects_rootless_name_key ON projects(name_key) WHERE root_path IS NULL AND name_key <> '';
