CREATE TABLE IF NOT EXISTS group_messages (
 sequence INTEGER PRIMARY KEY AUTOINCREMENT,
 group_id INTEGER NOT NULL,
 message_key TEXT NOT NULL,
 message_id INTEGER NOT NULL,
 user_id INTEGER NOT NULL,
 role TEXT NOT NULL,
 created_at TEXT NOT NULL,
 payload_json TEXT NOT NULL,
 UNIQUE(group_id,message_key)
);
CREATE INDEX IF NOT EXISTS group_messages_group_sequence ON group_messages(group_id,sequence);
CREATE TABLE IF NOT EXISTS group_progress (
 group_id INTEGER PRIMARY KEY,
 learned_through INTEGER NOT NULL DEFAULT 0,
 decided_through INTEGER NOT NULL DEFAULT 0,
 last_learned TEXT NOT NULL DEFAULT '',
 last_decided TEXT NOT NULL DEFAULT '',
 last_replied TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS llm_requests (
 sequence INTEGER PRIMARY KEY AUTOINCREMENT,
 id TEXT NOT NULL UNIQUE,
 session_id TEXT NOT NULL,
 turn_id TEXT NOT NULL,
 task TEXT NOT NULL,
 provider TEXT NOT NULL,
 model TEXT NOT NULL,
 created_at TEXT NOT NULL,
 completed_at TEXT NOT NULL DEFAULT '',
 request_json TEXT NOT NULL,
 response_json TEXT,
 error TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS llm_requests_session_sequence ON llm_requests(session_id,sequence DESC);
CREATE TABLE IF NOT EXISTS runtime_logs (
 sequence INTEGER PRIMARY KEY AUTOINCREMENT,
 created_at TEXT NOT NULL,
 kind TEXT NOT NULL,
 payload TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS runtime_logs_kind_sequence ON runtime_logs(kind,sequence DESC);
CREATE TABLE IF NOT EXISTS runtime_markers (name TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS binary_outputs (name TEXT PRIMARY KEY, kind TEXT NOT NULL, metadata_json TEXT NOT NULL, content BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS transfer_jobs (id TEXT PRIMARY KEY, updated_at TEXT NOT NULL, payload_json TEXT NOT NULL);
