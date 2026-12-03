package state

import (
	"reflect"
	"strings"

	openai "github.com/sashabaranov/go-openai"
)

// WorkingContext is a replaceable projection of the append-only transcript.
// Through is an exclusive raw-message offset, never an offset into a prompt.
type WorkingContext struct {
	Summary  string `json:"summary,omitempty"`
	Through  int    `json:"through"`
	Revision uint64 `json:"revision"`
}

func (sm *StateManager) WorkingHistory(sessionID string) ([]openai.ChatCompletionMessage, WorkingContext) {
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	if session := sm.sessions[sessionID]; session != nil {
		return append([]openai.ChatCompletionMessage(nil), session.Conversation...), session.WorkingContext
	}
	return nil, WorkingContext{}
}

func (sm *StateManager) GetWorkingContext(sessionID string) WorkingContext {
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	if session := sm.sessions[sessionID]; session != nil {
		return session.WorkingContext
	}
	return WorkingContext{}
}

// CommitWorkingContext rejects late summaries after resets or competing updates.
// Appending new transcript messages does not invalidate an unchanged prefix.
func (sm *StateManager) CommitWorkingContext(sessionID string, expected WorkingContext, prefix []openai.ChatCompletionMessage, summary string) bool {
	if strings.TrimSpace(summary) == "" || len(prefix) <= expected.Through {
		return false
	}
	sm.mu.Lock()
	session := sm.sessions[sessionID]
	if session == nil || session.WorkingContext != expected || len(session.Conversation) < len(prefix) || !reflect.DeepEqual(session.Conversation[:len(prefix)], prefix) {
		sm.mu.Unlock()
		return false
	}
	session.WorkingContext = WorkingContext{Summary: strings.TrimSpace(summary), Through: len(prefix), Revision: expected.Revision + 1}
	sm.mu.Unlock()
	sm.markDirty()
	return true
}
