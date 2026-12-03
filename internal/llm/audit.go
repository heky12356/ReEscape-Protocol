package llm

import (
	"context"
	"database/sql"
	"encoding/json"
	"sync/atomic"
	"time"

	openai "github.com/sashabaranov/go-openai"
)

type RequestScope struct{ SessionID, TurnID string }
type requestScopeKey struct{}

func WithRequestScope(ctx context.Context, sessionID, turnID string) context.Context {
	return context.WithValue(ctx, requestScopeKey{}, RequestScope{sessionID, turnID})
}

var auditDatabase atomic.Pointer[sql.DB]

func SetAuditDatabase(db *sql.DB) { auditDatabase.Store(db) }

func beginAudit(ctx context.Context, id string, task Task, provider string, request openai.ChatCompletionRequest) (func(openai.ChatCompletionResponse, error) error, error) {
	db := auditDatabase.Load()
	if db == nil {
		return func(openai.ChatCompletionResponse, error) error { return nil }, nil
	}
	scope, _ := ctx.Value(requestScopeKey{}).(RequestScope)
	data, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO llm_requests(id,session_id,turn_id,task,provider,model,created_at,request_json) VALUES(?,?,?,?,?,?,?,?)`, id, scope.SessionID, scope.TurnID, task.String(), provider, request.Model, time.Now().UTC().Format(time.RFC3339Nano), string(data))
	if err != nil {
		return nil, err
	}
	return func(response openai.ChatCompletionResponse, callErr error) error {
		encoded, _ := json.Marshal(response)
		message := ""
		if callErr != nil {
			message = callErr.Error()
		}
		saveCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, saveErr := db.ExecContext(saveCtx, `UPDATE llm_requests SET completed_at=?,response_json=?,error=? WHERE id=?`, time.Now().UTC().Format(time.RFC3339Nano), string(encoded), message, id)
		return saveErr
	}, nil
}
