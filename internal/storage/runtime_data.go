package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"project-yume/internal/model"
)

type GroupEvent struct {
	TurnID    string              `json:"turn_id,omitempty"`
	Trigger   string              `json:"trigger,omitempty"`
	RawEvent  json.RawMessage     `json:"raw_event,omitempty"`
	Sequence  int64               `json:"sequence"`
	GroupID   int64               `json:"group_id"`
	MessageID int64               `json:"message_id"`
	UserID    int64               `json:"user_id"`
	Role      string              `json:"role"`
	At        time.Time           `json:"at"`
	Text      string              `json:"text"`
	Nickname  string              `json:"nickname,omitempty"`
	ReplyTo   int64               `json:"reply_to,omitempty"`
	Mentions  []int64             `json:"mentions,omitempty"`
	SelfID    int64               `json:"self_id,omitempty"`
	Parts     []model.MessagePart `json:"parts,omitempty"`
}

func (p *Persistence) AppendGroupEvent(ctx context.Context, key string, event GroupEvent) (GroupEvent, bool, error) {
	data, err := json.Marshal(event)
	if err != nil {
		return event, false, err
	}
	result, err := p.ExecWrite(ctx, `INSERT INTO group_messages(group_id,message_key,message_id,user_id,role,created_at,payload_json) VALUES(?,?,?,?,?,?,?) ON CONFLICT(group_id,message_key) DO NOTHING`, event.GroupID, key, event.MessageID, event.UserID, event.Role, event.At.UTC().Format(time.RFC3339Nano), string(data))
	if err != nil {
		return event, false, err
	}
	n, err := result.RowsAffected()
	if err != nil || n == 0 {
		return event, false, err
	}
	event.Sequence, err = result.LastInsertId()
	return event, true, err
}

func (p *Persistence) GroupEvents(ctx context.Context, groupID, after int64, limit int) ([]GroupEvent, error) {
	query := `SELECT sequence,payload_json FROM group_messages WHERE group_id=? AND sequence>? ORDER BY sequence`
	args := []any{groupID, after}
	if limit > 0 {
		query += " LIMIT ?"
		args = append(args, limit)
	}
	rows, err := p.database.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := []GroupEvent{}
	for rows.Next() {
		var e GroupEvent
		var raw []byte
		var seq int64
		if err = rows.Scan(&seq, &raw); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(raw, &e); err != nil {
			return nil, err
		}
		e.Sequence = seq
		events = append(events, e)
	}
	return events, rows.Err()
}

type GroupProgress struct {
	LearnedThrough, DecidedThrough        int64
	LastLearned, LastDecided, LastReplied time.Time
}

func (p *Persistence) GroupProgress(ctx context.Context, id int64) (GroupProgress, error) {
	var result GroupProgress
	var learned, decided, replied string
	err := p.database.QueryRowContext(ctx, `SELECT learned_through,decided_through,last_learned,last_decided,last_replied FROM group_progress WHERE group_id=?`, id).Scan(&result.LearnedThrough, &result.DecidedThrough, &learned, &decided, &replied)
	if err == sql.ErrNoRows {
		return result, nil
	}
	result.LastLearned, _ = time.Parse(time.RFC3339Nano, learned)
	result.LastDecided, _ = time.Parse(time.RFC3339Nano, decided)
	result.LastReplied, _ = time.Parse(time.RFC3339Nano, replied)
	return result, err
}
func (p *Persistence) SaveGroupProgress(ctx context.Context, id int64, v GroupProgress) error {
	_, err := p.ExecWrite(ctx, `INSERT INTO group_progress(group_id,learned_through,decided_through,last_learned,last_decided,last_replied) VALUES(?,?,?,?,?,?) ON CONFLICT(group_id) DO UPDATE SET learned_through=excluded.learned_through,decided_through=excluded.decided_through,last_learned=excluded.last_learned,last_decided=excluded.last_decided,last_replied=excluded.last_replied`, id, v.LearnedThrough, v.DecidedThrough, formatOptionalTime(v.LastLearned), formatOptionalTime(v.LastDecided), formatOptionalTime(v.LastReplied))
	return err
}

// SaveGroupDecisionProgress updates only the participation cursor. Learning
// runs in an independent worker and must not be overwritten by a stale snapshot.
func (p *Persistence) SaveGroupDecisionProgress(ctx context.Context, id int64, v GroupProgress) error {
	_, err := p.ExecWrite(ctx, `INSERT INTO group_progress(group_id,learned_through,decided_through,last_learned,last_decided,last_replied) VALUES(?,0,?, '',?,?) ON CONFLICT(group_id) DO UPDATE SET decided_through=excluded.decided_through,last_decided=excluded.last_decided,last_replied=MAX(last_replied,excluded.last_replied)`, id, v.DecidedThrough, formatOptionalTime(v.LastDecided), formatOptionalTime(v.LastReplied))
	return err
}

// SaveGroupLearningProgress updates only the expression-learning cursor.
func (p *Persistence) SaveGroupLearningProgress(ctx context.Context, id int64, v GroupProgress) error {
	_, err := p.ExecWrite(ctx, `INSERT INTO group_progress(group_id,learned_through,decided_through,last_learned,last_decided,last_replied) VALUES(?,?,0,?,'','') ON CONFLICT(group_id) DO UPDATE SET learned_through=excluded.learned_through,last_learned=excluded.last_learned`, id, v.LearnedThrough, formatOptionalTime(v.LastLearned))
	return err
}
func formatOptionalTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

type RequestRecord struct {
	Sequence    int64           `json:"sequence"`
	ID          string          `json:"id"`
	SessionID   string          `json:"sessionId"`
	TurnID      string          `json:"turnId"`
	Task        string          `json:"task"`
	Provider    string          `json:"provider"`
	Model       string          `json:"model"`
	CreatedAt   string          `json:"createdAt"`
	CompletedAt string          `json:"completedAt"`
	Request     json.RawMessage `json:"request,omitempty"`
	Response    json.RawMessage `json:"response,omitempty"`
	Error       string          `json:"error"`
}

func (p *Persistence) Requests(ctx context.Context, sessionID string, before int64, limit int) ([]RequestRecord, error) {
	if limit < 1 || limit > 100 {
		return nil, fmt.Errorf("limit must be 1-100")
	}
	query := `SELECT sequence,id,session_id,turn_id,task,provider,model,created_at,completed_at,error FROM llm_requests WHERE session_id=?`
	args := []any{sessionID}
	if before > 0 {
		query += " AND sequence<?"
		args = append(args, before)
	}
	query += " ORDER BY sequence DESC LIMIT ?"
	args = append(args, limit)
	rows, err := p.database.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RequestRecord{}
	for rows.Next() {
		var v RequestRecord
		if err = rows.Scan(&v.Sequence, &v.ID, &v.SessionID, &v.TurnID, &v.Task, &v.Provider, &v.Model, &v.CreatedAt, &v.CompletedAt, &v.Error); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
func (p *Persistence) Request(ctx context.Context, session, id string) (RequestRecord, error) {
	var v RequestRecord
	var req, res []byte
	err := p.database.QueryRowContext(ctx, `SELECT sequence,id,session_id,turn_id,task,provider,model,created_at,completed_at,request_json,response_json,error FROM llm_requests WHERE session_id=? AND id=?`, session, id).Scan(&v.Sequence, &v.ID, &v.SessionID, &v.TurnID, &v.Task, &v.Provider, &v.Model, &v.CreatedAt, &v.CompletedAt, &req, &res, &v.Error)
	v.Request = req
	v.Response = res
	return v, err
}
