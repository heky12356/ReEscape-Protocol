package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"project-yume/internal/agent"
	"project-yume/internal/config"
	"project-yume/internal/connect"
	"project-yume/internal/llm"
	"project-yume/internal/model"
	"project-yume/internal/state"
	"project-yume/internal/storage"
	"project-yume/internal/tools"
)

func TestGroupMembersGenerateConcurrentlyAndCommitInDeliveryOrder(t *testing.T) {
	cfg := config.GetConfig()
	previous := *cfg
	t.Cleanup(func() { *cfg = previous })
	cfg.GroupChat = config.DefaultGroupChatConfig()
	cfg.GroupChat.Groups = []config.GroupPolicy{{ID: 42, Observe: true}}
	cfg.GroupReplyConcurrency = 1
	cfg.GroupReplyMergeWindowMs = 0
	cfg.EnableSkills = false
	cfg.EnableEmotionalMemory = false
	cfg.EnableStyleLearning = false
	cfg.EnableLongTermMemory = false
	sm := state.GetManager()
	sm.ClearAllSessions()
	t.Cleanup(sm.ClearAllSessions)
	p, err := storage.OpenPersistence(storage.PersistenceOptions{Backend: "sqlite", DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	provider := &controlledTurnProvider{calls: make(chan *pendingTurnCompletion, 10), stop: ctx.Done()}
	o, _ := llm.NewOrchestrator([]llm.Provider{provider}, nil)
	runtime := agent.NewRuntimeWithOrchestrator(tools.NewRegistry(), nil, agent.Budget{MaxSteps: 1, TotalTimeout: 15 * time.Second}, o)
	g := NewGroupChatManager(p, agent.NewRuntimeHandle(runtime), nil)
	sent := make(chan string, 5)
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peer, e := upgrader.Upgrade(w, r, nil)
		if e != nil {
			return
		}
		defer peer.Close()
		for n := 0; ; n++ {
			var request struct {
				Action string          `json:"action"`
				Echo   string          `json:"echo"`
				Params json.RawMessage `json:"params"`
			}
			if peer.ReadJSON(&request) != nil {
				return
			}
			sent <- string(request.Params)
			if peer.WriteJSON(model.APIResponse{Status: "ok", Echo: request.Echo, Data: json.RawMessage(fmt.Sprintf(`{"message_id":%d}`, 900+n))}) != nil {
				return
			}
		}
	}))
	defer server.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer connect.Close(conn)
	go func() {
		for {
			_, raw, e := conn.ReadMessage()
			if e != nil {
				return
			}
			connect.DispatchAPIResponse(raw)
		}
	}()
	observe := func(mid, uid int64, text string) {
		t.Helper()
		if e := g.Observe(ctx, model.Msg{Type: 0, Group_id: 42, User_id: uid, MessageID: mid, SelfID: 99, Mentions: []int64{99}, Time: time.Now().Unix(), Message: text}); e != nil {
			t.Fatal(e)
		}
	}
	observe(101, 1, "question-A")
	observe(102, 2, "question-B")
	var pending sync.WaitGroup
	defer pending.Wait()
	if err = g.dispatchReplies(ctx, conn, 42, &pending); err != nil {
		t.Fatal(err)
	}
	first := nextTurnCompletion(t, provider)
	select {
	case <-provider.calls:
		t.Fatal("per-group concurrency limit ignored")
	default:
	}
	cfg.GroupReplyConcurrency = 0 // Zero removes the group cap without changing member serialization.
	if err = g.dispatchReplies(ctx, conn, 42, &pending); err != nil {
		t.Fatal(err)
	}
	second := nextTurnCompletion(t, provider)
	var a, b *pendingTurnCompletion
	for _, call := range []*pendingTurnCompletion{first, second} {
		last := call.request.Messages[len(call.request.Messages)-1].Content
		if strings.Contains(last, "question-A") {
			a = call
		} else if strings.Contains(last, "question-B") {
			b = call
		}
	}
	if a == nil || b == nil {
		t.Fatal("different members did not get independent turn packets")
	}
	// B can finish and reach OneBot while A is still generating.
	b.reply <- "reply-B"
	select {
	case body := <-sent:
		if !strings.Contains(body, "reply-B") {
			t.Fatal(body)
		}
	case <-ctx.Done():
		t.Fatal("B was blocked by A")
	}
	observe(103, 1, "question-A-next")
	if err = g.dispatchReplies(ctx, conn, 42, &pending); err != nil {
		t.Fatal(err)
	}
	select {
	case <-provider.calls:
		t.Fatal("same member generated two turns simultaneously")
	default:
	}
	a.reply <- "reply-A"
	select {
	case body := <-sent:
		if !strings.Contains(body, "reply-A") {
			t.Fatal(body)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	pending.Wait()
	if err = g.dispatchReplies(ctx, conn, 42, &pending); err != nil {
		t.Fatal(err)
	}
	next := nextTurnCompletion(t, provider)
	encoded, _ := json.Marshal(next.request.Messages)
	if !strings.Contains(string(encoded), "reply-B") || !strings.Contains(string(encoded), "reply-A") {
		t.Fatal("next turn did not see committed shared history")
	}
	// The original frozen requests never acquire later assistant replies.
	for _, call := range []*pendingTurnCompletion{a, b} {
		data, _ := json.Marshal(call.request.Messages)
		if strings.Contains(string(data), "reply-B") {
			t.Fatal("in-flight snapshot mutated")
		}
	}
	next.reply <- "reply-A-next"
	pending.Wait()
	events, err := p.GroupEvents(ctx, 42, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var replies []string
	for _, e := range events {
		if e.Role == "assistant" {
			replies = append(replies, e.Text)
		}
	}
	if strings.Join(replies, ",") != "reply-B,reply-A,reply-A-next" {
		t.Fatal("lost or reordered delivered history", replies)
	}
}
