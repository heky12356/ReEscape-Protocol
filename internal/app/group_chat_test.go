package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"project-yume/internal/config"
	"project-yume/internal/llm"
	"project-yume/internal/memory"
	"project-yume/internal/model"
	"project-yume/internal/state"
	"project-yume/internal/storage"

	openai "github.com/sashabaranov/go-openai"
)

type groupTestProvider struct{ decisions, learning int }

func (p *groupTestProvider) Name() string { return "group-test" }
func (p *groupTestProvider) Complete(_ context.Context, r openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
	if len(r.Tools) > 0 {
		p.decisions++
		return openai.ChatCompletionResponse{}, errors.New("decision unavailable")
	}
	p.learning++
	return openai.ChatCompletionResponse{Choices: []openai.ChatCompletionChoice{{Message: openai.ChatCompletionMessage{Role: "assistant", Content: `{"expressions":[],"personality":[]}`}, FinishReason: openai.FinishReasonStop}}}, nil
}

func TestGroupObserverPersistsSilentMessagesAndLearnsWhenDecisionFails(t *testing.T) {
	ctx := context.Background()
	cfg := config.GetConfig()
	old := *cfg
	t.Cleanup(func() { *cfg = old })
	cfg.Character = t.Name()
	cfg.EnableStyleLearning = true
	cfg.GroupChat = config.DefaultGroupChatConfig()
	cfg.GroupChat.Autonomous = true
	cfg.GroupChat.Groups = []config.GroupPolicy{{ID: 551100, Observe: true, Learn: true, Participate: true}}
	p, err := storage.OpenPersistence(storage.PersistenceOptions{Backend: "sqlite", DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	sm := state.GetManager()
	sm.ClearAllSessions()
	defer sm.ClearAllSessions()
	if err = sm.ConfigurePersistence(p.Snapshots, nil); err != nil {
		t.Fatal(err)
	}
	defer sm.ConfigurePersistence(nil, nil)
	if err = memory.GetStyleManager().ConfigurePersistence(p.Snapshots, nil); err != nil {
		t.Fatal(err)
	}
	defer memory.GetStyleManager().ConfigurePersistence(nil, nil)
	g := NewGroupChatManager(p, nil, nil)
	provider := &groupTestProvider{}
	o, _ := llm.NewOrchestrator([]llm.Provider{provider}, nil)
	g.orchestrator = func() *llm.Orchestrator { return o }
	msg := model.Msg{Type: 0, Group_id: 551100, User_id: 17, MessageID: 9911, SelfID: 88, Time: time.Now().Unix(), Message: "好耶，来群里观察", Nickname: "群成员"}
	for range 2 {
		if err = g.Observe(ctx, msg); err != nil {
			t.Fatal(err)
		}
	}
	unknown := msg
	unknown.Group_id = 999
	if err = g.Observe(ctx, unknown); err != nil {
		t.Fatal(err)
	}
	if err = g.process(ctx, nil, 551100); err == nil {
		t.Fatal("expected decision failure")
	}
	events, err := p.GroupEvents(ctx, 551100, 0, 0)
	if err != nil || len(events) != 1 || events[0].Nickname != "群成员" {
		t.Fatal(events, err)
	}
	progress, err := p.GroupProgress(ctx, 551100)
	if err != nil || progress.LearnedThrough == 0 || provider.learning != 1 || provider.decisions != 1 {
		t.Fatalf("learning was blocked by decision failure: %+v %+v %v", progress, provider, err)
	}
	if len(sm.GetConversation("group:551100")) != 1 || len(sm.GetConversation("private:17")) != 0 {
		t.Fatal("group and private sessions were not separate")
	}
	// Rebuild memory from durable events after an unflushed process loss.
	sm.ClearAllSessions()
	restored := NewGroupChatManager(p, nil, nil)
	_, history, err := restored.snapshot(ctx, 551100)
	if err != nil || len(history) != 1 {
		t.Fatal("lost silent history on restart", err)
	}
	cfg.GroupChat.Autonomous = false
	cfg.GroupChat.Groups[0].Learn = false
	addressed := msg
	addressed.MessageID = 9912
	addressed.Mentions = []int64{88}
	if err = g.Observe(ctx, addressed); err != nil {
		t.Fatal(err)
	}
	if err = g.process(ctx, nil, 551100); err == nil {
		t.Fatal("expected unavailable reply runtime")
	}
	retryProgress, err := p.GroupProgress(ctx, 551100)
	if err != nil || retryProgress.DecidedThrough != 0 {
		t.Fatal("generation failure consumed pending addressed messages", retryProgress, err)
	}
	unknownEvents, _ := p.GroupEvents(ctx, 999, 0, 0)
	if len(unknownEvents) != 0 {
		t.Fatal("observed a nonconfigured group")
	}
}
