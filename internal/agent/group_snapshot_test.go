package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	openai "github.com/sashabaranov/go-openai"
	"project-yume/internal/state"
)

func TestGroupSnapshotKeepsCheckpointAndDoesNotWaitForSummary(t *testing.T) {
	r, p := setupCompactionTest(t)
	sm := state.GetManager()
	sid := "group:42"
	sm.EnsureSession(sid, 0, 42, 0)
	for range 20 {
		sm.RecordUserTurn(sid, openai.ChatCompletionMessage{Role: "user", Content: strings.Repeat("old-context-", 600)}, time.Now())
	}
	history, checkpoint := sm.WorkingHistory(sid)
	turn := NewTurnContext(TurnInput{SessionID: sid, GroupID: 42, UserID: 1, Message: "current-question", HistorySnapshot: history, WorkingContextSnapshot: &checkpoint})
	// A later background checkpoint must not replace this turn's checkpoint.
	if !sm.CommitWorkingContext(sid, checkpoint, history[:10], "later-checkpoint") {
		t.Fatal("checkpoint commit failed")
	}
	messages, err := r.prepareMessages(context.Background(), turn, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.requests) != 0 {
		t.Fatal("foreground reply synchronously requested compaction")
	}
	if estimateRequestTokens(messages, nil) > requestContextBudget().hard {
		t.Fatal("foreground request exceeded hard limit")
	}
	for _, m := range messages {
		if strings.Contains(m.Content, "later-checkpoint") {
			t.Fatal("frozen checkpoint changed")
		}
	}
	if sm.GetWorkingContext(sid).Summary != "later-checkpoint" {
		t.Fatal("local trimming mutated shared checkpoint")
	}
}

func TestTurnSnapshotDeepCopiesMultimodalHistory(t *testing.T) {
	history := []openai.ChatCompletionMessage{{Role: "user", MultiContent: []openai.ChatMessagePart{{Type: openai.ChatMessagePartTypeImageURL, ImageURL: &openai.ChatMessageImageURL{URL: "original"}}}}}
	checkpoint := state.WorkingContext{Summary: "original"}
	turn := NewTurnContext(TurnInput{HistorySnapshot: history, WorkingContextSnapshot: &checkpoint})
	history[0].MultiContent[0].ImageURL.URL = "changed"
	checkpoint.Summary = "changed"
	if turn.frozenHistory[0].MultiContent[0].ImageURL.URL != "original" || turn.frozenCheckpoint.Summary != "original" {
		t.Fatal("snapshot shares mutable data")
	}
}
