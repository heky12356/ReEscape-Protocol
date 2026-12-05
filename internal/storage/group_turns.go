package storage

import (
	"context"
	"database/sql"
	"time"
)

// ReserveGroupTurn runs on the serialized writer, so a group's concurrent
// generations cannot both spend its last slot. One reservation is one turn.
func (p *Persistence) ReserveGroupTurn(ctx context.Context, id, target int64, turn string, limit int, cooldown time.Duration, now time.Time) (bool, error) {
	reserved := false
	err := p.Write(ctx, func(ctx context.Context, db *sql.DB) error {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		var active, sent int
		var last string
		err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM group_turns WHERE group_id=? AND trigger='autonomous' AND status='reserved'`, id).Scan(&active)
		if err != nil {
			return err
		}
		if active > 0 {
			return nil
		}
		err = tx.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(MAX(sent_at),'') FROM group_turns WHERE group_id=? AND trigger='autonomous' AND status='sent' AND sent_at>?`, id, readModelTime(now.Add(-time.Hour))).Scan(&sent, &last)
		if err != nil {
			return err
		}
		lastAt, _ := time.Parse(time.RFC3339Nano, last)
		if (limit > 0 && sent >= limit) || (!lastAt.IsZero() && now.Sub(lastAt) < cooldown) {
			return nil
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO group_turns(turn_id,group_id,target_sequence,trigger,status,created_at) VALUES(?,?,?,'autonomous','reserved',?) ON CONFLICT(group_id,target_sequence,trigger) DO NOTHING`, turn, id, target, readModelTime(now))
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		reserved = n == 1
		return tx.Commit()
	})
	return reserved, err
}

func (p *Persistence) FinishAutonomousTurn(ctx context.Context, turn string, sent bool, now time.Time) error {
	if sent {
		_, err := p.ExecWrite(ctx, `UPDATE group_turns SET status='sent',sent_at=? WHERE turn_id=? AND status='reserved'`, readModelTime(now), turn)
		return err
	}
	// A cancelled target remains claimed by the decision cursor, while its slot
	// is immediately reusable by a later target.
	_, err := p.ExecWrite(ctx, `UPDATE group_turns SET status='cancelled' WHERE turn_id=? AND status='reserved'`, turn)
	return err
}

func (p *Persistence) RecoverAutonomousTurns(ctx context.Context) error {
	// Never replay an uncertain send after a crash.
	// A durable aggregate receipt can settle a reservation if the process
	// stopped between saving that receipt and consuming the budget.
	_, err := p.ExecWrite(ctx, `UPDATE group_turns SET
	 status=CASE WHEN EXISTS(SELECT 1 FROM deliveries d WHERE d.turn_id=group_turns.turn_id AND d.status IN ('delivered','partial')) THEN 'sent' ELSE 'unknown' END,
	 sent_at=COALESCE((SELECT MAX(d.updated_at) FROM deliveries d WHERE d.turn_id=group_turns.turn_id AND d.status IN ('delivered','partial')),'')
	 WHERE status='reserved'`)
	return err
}

func (p *Persistence) AutonomousTurnsLastHour(ctx context.Context, id int64, now time.Time) (int, error) {
	var n int
	err := p.database.QueryRowContext(ctx, `SELECT COUNT(*) FROM group_turns WHERE group_id=? AND trigger='autonomous' AND status='sent' AND sent_at>?`, id, readModelTime(now.Add(-time.Hour))).Scan(&n)
	return n, err
}
