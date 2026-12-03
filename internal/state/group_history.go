package state

import (
	"fmt"
	"reflect"

	openai "github.com/sashabaranov/go-openai"
)

func GroupSessionID(id int64) string { return fmt.Sprintf("group:%d", id) }

// ReconcileGroupHistory restores the durable event timeline after a crash.
func (sm *StateManager) ReconcileGroupHistory(groupID int64, history []openai.ChatCompletionMessage) {
	sm.mu.Lock()
	session := sm.ensureSessionLocked(GroupSessionID(groupID), 0, groupID, 0)
	n := min(len(session.Conversation), len(history))
	if !reflect.DeepEqual(session.Conversation[:n], history[:n]) || session.WorkingContext.Through > len(history) {
		session.WorkingContext = WorkingContext{Revision: session.WorkingContext.Revision + 1}
	}
	session.Conversation = append([]openai.ChatCompletionMessage(nil), history...)
	sm.mu.Unlock()
	sm.markDirty()
}
