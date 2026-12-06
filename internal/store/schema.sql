CREATE TABLE IF NOT EXISTS devices (
	id             TEXT PRIMARY KEY,
	name           TEXT NOT NULL,
	os             TEXT NOT NULL DEFAULT '',
	default_client TEXT NOT NULL DEFAULT '',
	token_hash     TEXT NOT NULL UNIQUE,
	last_seen_at   TEXT,
	last_workspace TEXT NOT NULL DEFAULT '',
	revoked_at     TEXT,
	created_at     TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS tasks (
	id             TEXT PRIMARY KEY,
	title          TEXT NOT NULL,
	project        TEXT NOT NULL DEFAULT '',
	status         TEXT NOT NULL,
	goal           TEXT NOT NULL DEFAULT '',
	current_state  TEXT NOT NULL DEFAULT '',
	next_steps     TEXT NOT NULL DEFAULT '[]',
	last_device_id TEXT NOT NULL DEFAULT '',
	created_at     TEXT NOT NULL,
	updated_at     TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_tasks_status_updated ON tasks(status, updated_at DESC);

CREATE TABLE IF NOT EXISTS checkpoints (
	id         TEXT PRIMARY KEY,
	task_id    TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
	device_id  TEXT NOT NULL,
	client     TEXT NOT NULL DEFAULT '',
	workspace  TEXT NOT NULL DEFAULT '',
	summary    TEXT NOT NULL,
	decisions  TEXT NOT NULL DEFAULT '[]',
	blockers   TEXT NOT NULL DEFAULT '[]',
	artifacts  TEXT NOT NULL DEFAULT '[]',
	created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_checkpoints_task_created ON checkpoints(task_id, created_at ASC);

CREATE TABLE IF NOT EXISTS memories (
	id               TEXT PRIMARY KEY,
	kind             TEXT NOT NULL,
	scope            TEXT NOT NULL,
	content          TEXT NOT NULL,
	source_task_id   TEXT NOT NULL DEFAULT '',
	source_device_id TEXT NOT NULL DEFAULT '',
	status           TEXT NOT NULL,
	superseded_by    TEXT NOT NULL DEFAULT '',
	valid_from       TEXT NOT NULL,
	valid_until      TEXT,
	embedding        BLOB,
	created_at       TEXT NOT NULL,
	updated_at       TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_memories_status_updated ON memories(status, updated_at DESC);

CREATE TABLE IF NOT EXISTS raw_turns (
	id             TEXT PRIMARY KEY,
	device_id      TEXT NOT NULL,
	source_ide     TEXT NOT NULL,
	session_id     TEXT NOT NULL,
	turn_seq       INTEGER NOT NULL,
	workspace      TEXT NOT NULL DEFAULT '',
	git_branch     TEXT NOT NULL DEFAULT '',
	changed_files  TEXT NOT NULL DEFAULT '[]',
	user_text      TEXT NOT NULL DEFAULT '',
	assistant_text TEXT NOT NULL DEFAULT '',
	digested_at    TEXT,
	created_at     TEXT NOT NULL,
	UNIQUE(device_id, source_ide, session_id, turn_seq)
);

CREATE INDEX IF NOT EXISTS idx_raw_turns_undigested
	ON raw_turns(device_id, session_id, turn_seq)
	WHERE digested_at IS NULL;

CREATE VIRTUAL TABLE IF NOT EXISTS search_index USING fts5(
	entity_type UNINDEXED,
	entity_id UNINDEXED,
	device_id UNINDEXED,
	project UNINDEXED,
	kind UNINDEXED,
	created_at UNINDEXED,
	title,
	body,
	tokenize='trigram'
);
