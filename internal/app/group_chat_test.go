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
	if err = g.processInteraction(ctx, nil, 551100); err == nil {
		t.Fatal("expected decision failure")
	}
	if err = g.processLearning(ctx, 551100); err != nil {
		t.Fatal(err)
	}
	events, err := p.GroupEvents(ctx, 551100, 0, 0)
	if err != nil || len(events) != 1 || events[0].Nickname != "群成员" {
		t.Fatal(events, err)
	}
	progress, err := p.GroupProgress(ctx, 551100)
	if err != nil || progress.LearnedThrough == 0 || progress.LastDecided.IsZero() || provider.learning != 1 || provider.decisions != 1 {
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
	if err = g.processInteraction(ctx, nil, 551100); err != nil {
		t.Fatal(err)
	}
	jobs, err := p.PendingGroupReplies(ctx, 551100, time.Now().Add(time.Hour))
	if err != nil || len(jobs) != 1 {
		t.Fatalf("mention was not queued: %+v %v", jobs, err)
	}
	if _, err = g.runQueuedReply(ctx, nil, jobs[0]); err == nil {
		t.Fatal("expected unavailable runtime")
	}
	waiting, err := p.HasPendingGroupReplies(ctx, 551100)
	if err != nil || !waiting {
		t.Fatal("generation failure consumed queued mention", err)
	}
	retryProgress, err := p.GroupProgress(ctx, 551100)
	if err != nil || retryProgress.DecidedThrough == 0 {
		t.Fatal("generation failure consumed pending addressed messages", retryProgress, err)
	}
	unknownEvents, _ := p.GroupEvents(ctx, 999, 0, 0)
	if len(unknownEvents) != 0 {
		t.Fatal("observed a nonconfigured group")
	}
}

func TestGroupPreviousMessageTimesExcludeCurrentTurn(t *testing.T) {
	base := time.Date(2026, 12, 3, 19, 0, 0, 0, time.UTC)
	events := []storage.GroupEvent{
		{Sequence: 1, Role: "user", At: base},
		{Sequence: 2, Role: "assistant", At: base.Add(time.Minute)},
		{Sequence: 3, Role: "user", At: base.Add(2 * time.Minute)},
		{Sequence: 4, Role: "assistant", At: base.Add(3 * time.Minute)},
		{Sequence: 5, Role: "user", At: base.Add(4 * time.Minute)},
	}
	user, assistant, interaction := groupPreviousMessageTimes(events, 5)
	if !user.Equal(events[2].At) || !assistant.Equal(events[3].At) || !interaction.Equal(events[3].At) {
		t.Fatalf("unexpected previous group times: user=%s assistant=%s interaction=%s", user, assistant, interaction)
	}
}

func TestFailedAddressedGroupReplyBacksOffAndAllowsNewMention(t *testing.T) {
	cfg := config.GetConfig()
	previous := *cfg
	t.Cleanup(func() { *cfg = previous })
	cfg.GroupChat = config.DefaultGroupChatConfig()
	cfg.GroupChat.Groups = []config.GroupPolicy{{ID: 551103, Observe: true}}
	p, err := storage.OpenPersistence(storage.PersistenceOptions{Backend: "sqlite", DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	g := NewGroupChatManager(p, nil, nil)
	now := time.Date(2026, 12, 3, 21, 55, 0, 0, time.UTC)
	events := []storage.GroupEvent{{Sequence: 1, GroupID: 551103, UserID: 17, Role: "user", Mentions: []int64{88}, SelfID: 88}}
	progress := storage.GroupProgress{}
	for _, step := range []struct {
		after   time.Duration
		wantErr bool
	}{
		{0, true},
		{5 * time.Second, false},
		{31 * time.Second, true},
		{61 * time.Second, false},
		{92 * time.Second, true},
	} {
		progress, err = g.decideReply(context.Background(), nil, nil, 551103, events, nil, progress, now.Add(step.after))
		if (err != nil) != step.wantErr || progress.DecidedThrough != 0 {
			t.Fatalf("retry at %s consumed pending messages or ignored backoff: %+v %v", step.after, progress, err)
		}
	}
	newMessage := events[0]
	newMessage.Sequence = 2
	events = append(events, newMessage)
	progress, err = g.decideReply(context.Background(), nil, nil, 551103, events, nil, progress, now.Add(93*time.Second))
	if err == nil || progress.DecidedThrough != 0 {
		t.Fatalf("a new mention was blocked by the previous message's failure: %+v %v", progress, err)
	}
	g.recordReplyAttempt(551103, 2, false, now.Add(92*time.Second))
	if g.replyRetryPending(551103, 2, now.Add(93*time.Second)) {
		t.Fatal("successful or attempted delivery did not clear the retry delay")
	}
}

func TestGroupHistoryPreservesImagesAndMemberMetadata(t *testing.T) {
	event := storage.GroupEvent{GroupID: 551103, UserID: 17, Role: "user", Text: "看看图片", Parts: []model.MessagePart{{Type: "image", URL: "https://example.test/group.png"}}}
	message := groupEventMessage(event)
	if message.Role != "user" || len(message.MultiContent) != 2 || message.MultiContent[0].Text != groupEventText(event) || message.MultiContent[1].ImageURL.URL != "https://example.test/group.png" {
		t.Fatalf("group image or attribution was lost: %+v", message)
	}
}

func TestAutonomousCooldownKeepsMessagesPending(t *testing.T) {
	ctx := context.Background()
	cfg := config.GetConfig()
	old := *cfg
	t.Cleanup(func() { *cfg = old })
	cfg.GroupChat = config.DefaultGroupChatConfig()
	cfg.GroupChat.Autonomous = true
	cfg.GroupChat.Groups = []config.GroupPolicy{{ID: 551101, Observe: true, Learn: true, Participate: true}}

	p, err := storage.OpenPersistence(storage.PersistenceOptions{Backend: "sqlite", DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	now := time.Date(2026, 12, 3, 19, 27, 36, 0, time.UTC)
	g := NewGroupChatManager(p, nil, nil)
	progress := storage.GroupProgress{LastReplied: now.Add(-10 * time.Second)}
	events := []storage.GroupEvent{{Sequence: 64, GroupID: 551101, UserID: 17, Role: "user", At: now, Text: "没事喊喊你"}}
	got, err := g.decideReply(ctx, nil, nil, 551101, events, nil, progress, now)
	if err != nil {
		t.Fatal(err)
	}
	if got.DecidedThrough != 0 || !got.LastDecided.IsZero() {
		t.Fatalf("cooldown consumed pending message: %+v", got)
	}
}

func TestAutonomousReplyQuotaCountsRepliesAndExcludesAddressedTurns(t *testing.T) {
	now := time.Date(2026, 12, 3, 19, 30, 44, 0, time.UTC)
	events := []storage.GroupEvent{
		{Sequence: 1, Role: "user", UserID: 17, SelfID: 88, Mentions: []int64{88}, At: now.Add(-2 * time.Minute)},
		{Sequence: 2, Role: "assistant", At: now.Add(-110 * time.Second)},
		{Sequence: 3, Role: "assistant", At: now.Add(-109 * time.Second)},
		{Sequence: 4, Role: "user", UserID: 17, SelfID: 88, At: now.Add(-time.Minute)},
		{Sequence: 5, Role: "assistant", At: now.Add(-59 * time.Second)},
		{Sequence: 6, Role: "assistant", At: now.Add(-58 * time.Second)},
	}
	if got := countAutonomousGroupReplies(events, map[int64]bool{}, now); got != 1 {
		t.Fatalf("expected one autonomous reply, got %d", got)
	}
}
