package state

import (
	"reflect"
	"sync"
	"testing"
	"time"

	openai "github.com/sashabaranov/go-openai"
	"project-yume/internal/storage"
)

func TestCheckpointPreservesArchiveAndSurvivesReload(t *testing.T) {
	sm := GetManager()
	sm.ClearAllSessions()
	t.Cleanup(sm.ClearAllSessions)
	store := storage.NewFileSnapshotStore(t.TempDir())
	if err := sm.ConfigurePersistence(store, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sm.ConfigurePersistence(nil, nil) })
	sm.EnsureSession("s", 1, 0, 1)
	sm.RecordUserTurn("s", openai.ChatCompletionMessage{Role: "user", Content: "我叫小鱼"}, time.Now())
	sm.RecordAssistantTurn("s", "记住了", time.Now(), false)
	history, cp := sm.WorkingHistory("s")
	if !sm.CommitWorkingContext("s", cp, history, "用户叫小鱼") {
		t.Fatal("checkpoint commit failed")
	}
	if !reflect.DeepEqual(history, sm.GetConversation("s")) {
		t.Fatal("compaction changed raw archive")
	}
	if err := sm.Flush(); err != nil {
		t.Fatal(err)
	}
	sm.ClearAllSessions()
	if err := sm.ConfigurePersistence(store, nil); err != nil {
		t.Fatal(err)
	}
	if sm.GetWorkingContext("s").Through != 2 || !reflect.DeepEqual(history, sm.GetConversation("s")) {
		t.Fatal("checkpoint/archive not restored")
	}
	_, old := sm.WorkingHistory("s")
	sm.ClearConversation("s")
	replacement := append(append([]openai.ChatCompletionMessage(nil), history...), openai.ChatCompletionMessage{Role: "user", Content: "extra"})
	sm.SetConversation("s", replacement)
	if sm.CommitWorkingContext("s", old, replacement, "stale") {
		t.Fatal("late checkpoint survived reset")
	}
	if sm.GetWorkingContext("s").Summary != "" {
		t.Fatal("reset retained stale checkpoint")
	}
}

func TestCheckpointConcurrentCommitsOnlyOneWins(t *testing.T) {
	sm := GetManager()
	sm.ClearAllSessions()
	t.Cleanup(sm.ClearAllSessions)
	sm.EnsureSession("cas", 1, 0, 1)
	sm.RecordUserTurn("cas", openai.ChatCompletionMessage{Role: "user", Content: "原始消息"}, time.Now())
	history, checkpoint := sm.WorkingHistory("cas")
	var wg sync.WaitGroup
	results := make(chan bool, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); results <- sm.CommitWorkingContext("cas", checkpoint, history, "摘要") }()
	}
	wg.Wait()
	close(results)
	wins := 0
	for success := range results {
		if success {
			wins++
		}
	}
	if wins != 1 || !reflect.DeepEqual(history, sm.GetConversation("cas")) {
		t.Fatal("competing compactions were not serialized")
	}
}
