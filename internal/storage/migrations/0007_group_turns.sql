CREATE TABLE IF NOT EXISTS group_turns (
    turn_id TEXT PRIMARY KEY,
    group_id INTEGER NOT NULL,
    target_sequence INTEGER NOT NULL,
    trigger TEXT NOT NULL,
    status TEXT NOT NULL,
    created_at TEXT NOT NULL,
    sent_at TEXT NOT NULL DEFAULT '',
    UNIQUE(group_id, target_sequence, trigger)
);
CREATE INDEX IF NOT EXISTS group_turn_budget ON group_turns(group_id, trigger, status, sent_at);
