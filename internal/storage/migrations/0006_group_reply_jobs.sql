CREATE TABLE IF NOT EXISTS group_reply_scans (
 group_id INTEGER PRIMARY KEY,
 through_sequence INTEGER NOT NULL
);
-- An upgrade must not replay mentions already consumed by the old dispatcher.
INSERT OR IGNORE INTO group_reply_scans SELECT group_id,decided_through FROM group_progress;
CREATE TABLE IF NOT EXISTS group_reply_jobs (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 group_id INTEGER NOT NULL,
 user_id INTEGER NOT NULL,
 status TEXT NOT NULL DEFAULT 'pending',
 target_json TEXT NOT NULL,
 last_at_ms INTEGER NOT NULL,
 ready_at_ms INTEGER NOT NULL,
 failures INTEGER NOT NULL DEFAULT 0,
 error TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS group_reply_jobs_pending ON group_reply_jobs(group_id,status,id);
CREATE INDEX IF NOT EXISTS group_reply_jobs_member ON group_reply_jobs(group_id,user_id,id);
