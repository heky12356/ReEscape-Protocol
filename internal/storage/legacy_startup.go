package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// ImportLegacySnapshots is a non-destructive, idempotent startup conversion.
// Existing database documents always win; the source JSON is never rewritten.
func (p *Persistence) ImportLegacySnapshots(ctx context.Context) error {
	if p.database == nil {
		return fmt.Errorf("SQLite is required")
	}
	for _, name := range migrationSnapshotNames {
		var exists bool
		if err := p.database.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM snapshots WHERE name=?)", name).Scan(&exists); err != nil {
			return err
		}
		if exists {
			continue
		}
		path := filepath.Join(p.status.DataDir, filepath.FromSlash(name))
		if err := rejectSymlinks(path); err != nil {
			return err
		}
		info, err := os.Stat(path)
		if os.IsNotExist(err) {
			path += ".bak"
			if err = rejectSymlinks(path); err != nil {
				return err
			}
			info, err = os.Stat(path)
		}
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Size() > MaxTransferArchiveBytes {
			return fmt.Errorf("invalid legacy snapshot %s", name)
		}
		data, err := NewFileSnapshotStore(p.status.DataDir).Load(name)
		if err != nil {
			return err
		}
		if !json.Valid(data) {
			return fmt.Errorf("invalid legacy JSON %s", name)
		}
		if name == "memory/conversation_history.json" {
			data, err = normalizeMigrationSessions(data)
			if err != nil {
				return err
			}
		}
		if err = p.Snapshots.Save(name, data); err != nil {
			return err
		}
	}
	return nil
}

// ImportLegacyEvents commits the projection and marker together. Stable IDs make
// an interrupted startup retry safe even for very old events without an ID.
func (p *Persistence) ImportLegacyEvents(ctx context.Context) error {
	return p.Write(ctx, func(ctx context.Context, database *sql.DB) error {
		tx, err := database.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		var done bool
		if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM runtime_markers WHERE name='legacy_events')").Scan(&done); err != nil || done {
			return err
		}
		var data []byte
		err = tx.QueryRowContext(ctx, "SELECT data FROM snapshots WHERE name='events/react_event_log.json'").Scan(&data)
		if err != nil { // A fresh database has no event snapshot.
			var exists bool
			if e := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM snapshots WHERE name='events/react_event_log.json')").Scan(&exists); e != nil {
				return e
			}
			if exists {
				return err
			}
		}
		var snapshot struct {
			Events []json.RawMessage `json:"events"`
		}
		if len(data) > 0 {
			if err = json.Unmarshal(data, &snapshot); err != nil {
				return err
			}
		}
		for index, raw := range snapshot.Events {
			var event struct {
				ID         string    `json:"id"`
				Type       string    `json:"type"`
				CreatedAt  time.Time `json:"created_at"`
				UserID     int64     `json:"user_id"`
				SessionID  string    `json:"session_id"`
				TurnID     string    `json:"turn_id"`
				IntentID   string    `json:"intent_id"`
				DeliveryID string    `json:"delivery_id"`
			}
			if err = json.Unmarshal(raw, &event); err != nil {
				return err
			}
			if event.Type == "" {
				return fmt.Errorf("legacy event has no type")
			}
			if event.ID == "" {
				event.ID = fmt.Sprintf("import-%x", sha256.Sum256(append([]byte(fmt.Sprintf("%d:", index)), raw...)))
			}
			var fields map[string]json.RawMessage
			if err = json.Unmarshal(raw, &fields); err != nil {
				return err
			}
			fields["id"], _ = json.Marshal(event.ID)
			delete(fields, "cursor")
			payload, _ := json.Marshal(fields)
			result, err := tx.ExecContext(ctx, `INSERT INTO events(id,type,created_at,user_id,session_id,turn_id,intent_id,delivery_id,payload_json) VALUES(?,?,?,?,?,?,?,?,?) ON CONFLICT(id) DO NOTHING`, event.ID, event.Type, readModelTime(event.CreatedAt), event.UserID, event.SessionID, event.TurnID, event.IntentID, event.DeliveryID, string(payload))
			if err != nil {
				return err
			}
			n, _ := result.RowsAffected()
			if n == 0 {
				continue
			}
			cursor, err := result.LastInsertId()
			if err != nil {
				return err
			}
			fields["cursor"], _ = json.Marshal(cursor)
			payload, _ = json.Marshal(fields)
			if _, err = tx.ExecContext(ctx, "UPDATE events SET payload_json=? WHERE id=?", string(payload), event.ID); err != nil {
				return err
			}
			if err = ProjectDeliveryEvent(ctx, tx, cursor, payload); err != nil {
				return err
			}
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO runtime_markers(name,value) VALUES('legacy_events','complete')"); err != nil {
			return err
		}
		return tx.Commit()
	})
}
