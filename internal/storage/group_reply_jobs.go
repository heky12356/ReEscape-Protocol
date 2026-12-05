package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

type GroupReplyJob struct {
	ID, GroupID, UserID int64
	Target              GroupEvent
	Failures            int
}

// Poll only the unseen event suffix; idle groups do not reload their full history.
func (p *Persistence) QueueObservedGroupReplies(ctx context.Context, id int64, window time.Duration) error {
	var through int64
	err := p.database.QueryRowContext(ctx, "SELECT through_sequence FROM group_reply_scans WHERE group_id=?", id).Scan(&through)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	events, err := p.GroupEvents(ctx, id, through, 0)
	if err != nil {
		return err
	}
	return p.QueueGroupReplies(ctx, id, events, window)
}

// QueueGroupReplies advances its own scan cursor atomically with enqueueing.
// The participation cursor can move independently without consuming these jobs.
func (p *Persistence) QueueGroupReplies(ctx context.Context, id int64, events []GroupEvent, window time.Duration) error {
	if len(events) == 0 {
		return nil
	}
	return p.Write(ctx, func(ctx context.Context, db *sql.DB) error {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		var through int64
		err = tx.QueryRowContext(ctx, "SELECT through_sequence FROM group_reply_scans WHERE group_id=?", id).Scan(&through)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if events[len(events)-1].Sequence <= through {
			return tx.Commit()
		}
		own := map[int64]bool{}
		for _, e := range events {
			if e.Role == "assistant" && e.MessageID != 0 {
				own[e.MessageID] = true
			}
		}
		for _, e := range events {
			if e.Sequence <= through || e.Role != "user" {
				continue
			}
			addressed := own[e.ReplyTo]
			for _, uid := range e.Mentions {
				addressed = addressed || (e.SelfID != 0 && uid == e.SelfID)
			}
			if !addressed && e.ReplyTo != 0 {
				if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM group_messages WHERE group_id=? AND message_id=? AND role='assistant')", id, e.ReplyTo).Scan(&addressed); err != nil {
					return err
				}
			}
			var jobID, last int64
			var status, raw string
			err = tx.QueryRowContext(ctx, "SELECT id,last_at_ms,status,target_json FROM group_reply_jobs WHERE group_id=? AND user_id=? ORDER BY id DESC LIMIT 1", id, e.UserID).Scan(&jobID, &last, &status, &raw)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			at := e.At.UnixMilli()
			// Repeated @/quote triggers for the same question share the in-flight
			// job, even when they arrive outside the short message merge window.
			if err == nil && at >= last && at-last <= 120000 && (status == "pending" || status == "running" || status == "sending") {
				var previous GroupEvent
				if decodeErr := json.Unmarshal([]byte(raw), &previous); decodeErr != nil {
					return decodeErr
				}
				if strings.TrimSpace(previous.Text) == strings.TrimSpace(e.Text) && previous.ReplyTo == e.ReplyTo && len(previous.Parts) == len(e.Parts) {
					previousParts, _ := json.Marshal(previous.Parts)
					currentParts, _ := json.Marshal(e.Parts)
					if string(previousParts) == string(currentParts) {
						continue
					}
				}
			}
			// Repeated @/quote triggers for the same question share the in-flight
			// job, even when they arrive outside the short message merge window.
			if err == nil && at >= last && at-last <= 120000 && (status == "pending" || status == "running" || status == "sending") {
				var previous GroupEvent
				if decodeErr := json.Unmarshal([]byte(raw), &previous); decodeErr != nil {
					return decodeErr
				}
				if strings.TrimSpace(previous.Text) == strings.TrimSpace(e.Text) && previous.ReplyTo == e.ReplyTo && len(previous.Parts) == len(e.Parts) {
					previousParts, _ := json.Marshal(previous.Parts)
					currentParts, _ := json.Marshal(e.Parts)
					if string(previousParts) == string(currentParts) {
						continue
					}
				}
			}
			continuous := err == nil && at >= last && at-last <= window.Milliseconds() && window > 0
			if !addressed && (!continuous || (status != "pending" && status != "running")) {
				continue
			}
			target := e
			target.RawEvent = nil
			if continuous && status == "pending" {
				if err = json.Unmarshal([]byte(raw), &target); err != nil {
					return err
				}
				target.Text += "\n" + e.Text
				target.Parts = append(target.Parts, e.Parts...)
				target.Sequence = e.Sequence
				// Keep the original addressed message as the native quote anchor.
				data, marshalErr := json.Marshal(target)
				if marshalErr != nil {
					return marshalErr
				}
				_, err = tx.ExecContext(ctx, "UPDATE group_reply_jobs SET target_json=?,last_at_ms=?,ready_at_ms=?,failures=0,error='' WHERE id=?", string(data), at, at+window.Milliseconds(), jobID)
			} else {
				data, marshalErr := json.Marshal(target)
				if marshalErr != nil {
					return marshalErr
				}
				_, err = tx.ExecContext(ctx, "INSERT INTO group_reply_jobs(group_id,user_id,target_json,last_at_ms,ready_at_ms) VALUES(?,?,?,?,?)", id, e.UserID, string(data), at, at+window.Milliseconds())
			}
			if err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO group_reply_scans(group_id,through_sequence) VALUES(?,?) ON CONFLICT(group_id) DO UPDATE SET through_sequence=MAX(through_sequence,excluded.through_sequence)", id, events[len(events)-1].Sequence)
		if err != nil {
			return err
		}
		return tx.Commit()
	})
}

func (p *Persistence) PendingGroupReplies(ctx context.Context, id int64, now time.Time) ([]GroupReplyJob, error) {
	rows, err := p.database.QueryContext(ctx, `SELECT j.id,j.user_id,j.target_json,j.failures FROM group_reply_jobs j
	 WHERE j.group_id=? AND j.status='pending' AND j.ready_at_ms<=?
	 AND NOT EXISTS (SELECT 1 FROM group_reply_jobs earlier WHERE earlier.group_id=j.group_id AND earlier.user_id=j.user_id AND earlier.id<j.id AND earlier.status IN ('pending','running','sending')) ORDER BY j.id`, id, now.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var jobs []GroupReplyJob
	for rows.Next() {
		j := GroupReplyJob{GroupID: id}
		var raw string
		if err = rows.Scan(&j.ID, &j.UserID, &raw, &j.Failures); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(raw), &j.Target); err != nil {
			return nil, err
		}
		jobs = append(jobs, j)
	}
	return jobs, rows.Err()
}

func (p *Persistence) ClaimGroupReply(ctx context.Context, job *GroupReplyJob) (bool, error) {
	claimed := false
	err := p.Write(ctx, func(ctx context.Context, db *sql.DB) error {
		var raw string
		err := db.QueryRowContext(ctx, `UPDATE group_reply_jobs SET status='running' WHERE id=? AND status='pending' AND ready_at_ms<=? RETURNING target_json,failures`, job.ID, time.Now().UnixMilli()).Scan(&raw, &job.Failures)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if err = json.Unmarshal([]byte(raw), &job.Target); err != nil {
			return err
		}
		claimed = true
		return nil
	})
	return claimed, err
}

func (p *Persistence) MarkGroupReplySending(ctx context.Context, id int64) error {
	_, err := p.ExecWrite(ctx, "UPDATE group_reply_jobs SET status='sending' WHERE id=? AND status='running'", id)
	return err
}

func (p *Persistence) FinishGroupReply(ctx context.Context, j GroupReplyJob, attempted bool, failure error) error {
	status, message, ready := "done", "", int64(0)
	if failure != nil {
		message = failure.Error()
	}
	if failure != nil && !attempted {
		status = "pending"
		ready = time.Now().Add(min(30*time.Second*time.Duration(1<<min(j.Failures, 4)), 5*time.Minute)).UnixMilli()
	}
	_, err := p.ExecWrite(ctx, "UPDATE group_reply_jobs SET status=?,error=?,ready_at_ms=?,failures=failures+? WHERE id=?", status, message, ready, boolInt(failure != nil), j.ID)
	return err
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

// A generation can be retried after restart; an uncertain send cannot safely be replayed.
func (p *Persistence) RecoverGroupReplies(ctx context.Context) error {
	return p.Write(ctx, func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, "UPDATE group_reply_jobs SET status=CASE status WHEN 'running' THEN 'pending' ELSE 'done' END,error=CASE status WHEN 'sending' THEN 'delivery outcome unknown after restart; not replayed' ELSE error END WHERE status IN ('running','sending')")
		return err
	})
}

func (p *Persistence) HasPendingGroupReplies(ctx context.Context, id int64) (bool, error) {
	var n int
	err := p.database.QueryRowContext(ctx, "SELECT COUNT(*) FROM group_reply_jobs WHERE group_id=? AND status IN ('pending','running','sending')", id).Scan(&n)
	return n > 0, err
}

func (p *Persistence) RecordGroupReplyTime(ctx context.Context, id int64, at time.Time) error {
	_, err := p.ExecWrite(ctx, "INSERT INTO group_progress(group_id,last_replied) VALUES(?,?) ON CONFLICT(group_id) DO UPDATE SET last_replied=MAX(last_replied,excluded.last_replied)", id, formatOptionalTime(at))
	return err
}
