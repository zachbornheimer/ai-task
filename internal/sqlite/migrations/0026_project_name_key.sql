-- A rootless project's name is its identity: two rows with the same name
-- key make `atask --project NAME` ambiguous and block the session that
-- created them. This column stores project.NameKey (the comparison key
-- `atask` already resolves names by) so the partial unique index below can
-- enforce one project per name at the storage layer — the read-then-insert
-- of AddProject cannot, because two concurrent creators both read "no
-- existing row" and both insert (PostgreSQL runs the read and the insert
-- in independent snapshots; a SQLite file serializes writers first, which
-- is why only remote boards carry duplicates).
--
-- Repository projects are not covered: they are distinguished by their
-- root path, and several may share a display name on purpose.
--
-- Rows predating this migration keep '' and are outside the index: their
-- name keys are backfilled by `atask project dedupe` (which also merges
-- the duplicate rows themselves), so opening a board that already carries
-- duplicates cannot fail here. Every insert and name update writes the
-- key, so the index covers every row a new write can create.
ALTER TABLE projects ADD COLUMN name_key TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX projects_rootless_name_key ON projects(name_key) WHERE root_path IS NULL AND name_key <> '';
