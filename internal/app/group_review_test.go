package app

import (
	"context"
	"fmt"
	openai "github.com/sashabaranov/go-openai"
	"project-yume/internal/agent"
	"project-yume/internal/config"
	"project-yume/internal/llm"
	"project-yume/internal/model"
	"project-yume/internal/state"
	"project-yume/internal/storage"
	"project-yume/internal/tools"
	"strings"
	"testing"
	"time"
)

type groupReviewProvider struct {
	calls  int
	handle func(openai.ChatCompletionRequest, int) string
}

func (p *groupReviewProvider) Name() string { return "group-review-test" }
func (p *groupReviewProvider) Complete(_ context.Context, req openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
	p.calls++
	return openai.ChatCompletionResponse{Choices: []openai.ChatCompletionChoice{{Message: openai.ChatCompletionMessage{Role: "assistant", Content: p.handle(req, p.calls)}}}}, nil
}

func TestGroupReviewerBoundsRevisionAndDirectFailureRetry(t *testing.T) {
	for _, mode := range []string{"revise-keep", "revise-again", "invalid-auto", "invalid-direct"} {
		t.Run(mode, func(t *testing.T) {
			cfg := config.GetConfig()
			old := *cfg
			t.Cleanup(func() { *cfg = old })
			cfg.EnableSkills = false
			cfg.EnableStyleLearning = false
			cfg.ContextWindowTokens = 32768
			p, err := storage.OpenPersistence(storage.PersistenceOptions{Backend: "sqlite", DataDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()
			provider := &groupReviewProvider{handle: func(req openai.ChatCompletionRequest, n int) string {
				if strings.HasPrefix(mode, "invalid") {
					return "broken"
				}
				if n == 2 {
					return "好。"
				}
				if n == 3 && mode == "revise-keep" {
					return `{"action":"KEEP"}`
				}
				fragment := "你呢？"
				if n == 3 {
					fragment = "好。"
				}
				return fmt.Sprintf(`{"action":"REVISE","issues":[{"fragment":%q,"requirement":"删除没有作用的追问"}]}`, fragment)
			}}
			o, _ := llm.NewOrchestrator([]llm.Provider{provider}, nil)
			g := NewGroupChatManager(p, nil, nil)
			g.orchestrator = func() *llm.Orchestrator { return o }
			target := storage.GroupEvent{Sequence: 1, GroupID: 42, UserID: 1, Role: "user", Text: "你好"}
			through := int64(0)
			turn := agent.NewTurnContext(agent.TurnInput{GroupID: 42, SessionID: "group:42", UserID: 1, Message: "你好"})
			draft, send, err := g.groupDraftReviewer(42, target, mode == "invalid-direct", participationOutcome{}, &through)(context.Background(), turn, "好。你呢？")
			if mode == "revise-keep" {
				if err != nil || !send || draft != "好。" || provider.calls != 3 {
					t.Fatal(draft, send, err, provider.calls)
				}
			} else {
				if send || (err != nil) != (mode == "invalid-direct") {
					t.Fatal(send, err)
				}
				want := 3
				if mode == "invalid-auto" {
					want = 1
				}
				if mode == "invalid-direct" {
					want = 2
				}
				if provider.calls != want {
					t.Fatal(provider.calls, want)
				}
			}
		})
	}
}

func TestAutonomousSendCancelledWhenContextChangesDuringReview(t *testing.T) {
	cfg := config.GetConfig()
	old := *cfg
	t.Cleanup(func() { *cfg = old })
	cfg.EnableSkills = false
	cfg.EnableStyleLearning = false
	cfg.EnableLongTermMemory = false
	cfg.EnableEmotionalMemory = false
	cfg.ContextWindowTokens = 32768
	cfg.AiMaxTokens = 512
	cfg.GroupChat = config.DefaultGroupChatConfig()
	cfg.GroupChat.Autonomous = true
	cfg.GroupChat.Groups = []config.GroupPolicy{{ID: 42, Observe: true, Participate: true}}
	sm := state.GetManager()
	sm.ClearAllSessions()
	t.Cleanup(sm.ClearAllSessions)
	p, err := storage.OpenPersistence(storage.PersistenceOptions{Backend: "sqlite", DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	var g *GroupChatManager
	provider := &groupReviewProvider{handle: func(req openai.ChatCompletionRequest, _ int) string {
		if strings.Contains(req.Messages[0].Content, "群聊发送前审查器") {
			if err := g.Observe(context.Background(), model.Msg{Type: 0, Group_id: 42, User_id: 2, MessageID: 2, Message: "这个我已经解答了", Time: time.Now().Unix()}); err != nil {
				t.Fatal(err)
			}
			return `{"action":"KEEP"}`
		}
		return "可以。"
	}}
	o, _ := llm.NewOrchestrator([]llm.Provider{provider}, nil)
	runtime := agent.NewRuntimeWithOrchestrator(tools.NewRegistry(), nil, agent.Budget{MaxSteps: 1, TotalTimeout: 5 * time.Second}, o)
	g = NewGroupChatManager(p, agent.NewRuntimeHandle(runtime), nil)
	if err := g.Observe(context.Background(), model.Msg{Type: 0, Group_id: 42, User_id: 1, MessageID: 1, Message: "谁知道这个问题", Time: time.Now().Unix()}); err != nil {
		t.Fatal(err)
	}
	events, history, err := g.snapshot(context.Background(), 42)
	if err != nil {
		t.Fatal(err)
	}
	// A nil connection would fail if this path reached delivery.
	attempted, err := g.reply(context.Background(), nil, 42, events[0], events, history, false, participationOutcome{Participate: true, Action: "answer"})
	if err != nil || attempted {
		t.Fatal("stale reply reached delivery", attempted, err)
	}
	if n, err := p.AutonomousTurnsLastHour(context.Background(), 42, time.Now()); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	latest, _, err := g.snapshot(context.Background(), 42)
	if err != nil || len(latest) != 2 {
		t.Fatal(latest, err)
	}
}

func TestGroupReviewRequiresConcreteIssuesAndAcceptsProviderTail(t *testing.T) {
	for _, tt := range []struct {
		body  string
		valid bool
	}{
		{`{"action":"KEEP"}</think>`, true},
		{`{"action":"DROP","reason":"已经有人充分回答"}`, true},
		{`{"action":"DROP"}`, false},
		{`{"action":"REVISE","issues":[{"fragment":"你呢？","requirement":"删除末尾无必要的追问"}]}`, true},
		{`{"action":"REVISE","issues":[]}`, false},
		{`{"action":"REVISE","issues":[{"fragment":"不存在","requirement":"更自然"}]}`, false},
		{`{"action":"unknown"}`, false},
	} {
		_, err := parseGroupReview(tt.body, "好。你呢？")
		if (err == nil) != tt.valid {
			t.Fatalf("%s: %v", tt.body, err)
		}
	}
}
