package app

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"project-yume/internal/config"
	"project-yume/internal/llm"
	"project-yume/internal/storage"

	openai "github.com/sashabaranov/go-openai"
)

type participationProvider struct {
	arguments string
	request   openai.ChatCompletionRequest
	deadline  time.Time
}

func (p *participationProvider) Name() string { return "participation-test" }
func (p *participationProvider) Complete(ctx context.Context, request openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
	p.request = request
	p.deadline, _ = ctx.Deadline()
	return openai.ChatCompletionResponse{Choices: []openai.ChatCompletionChoice{{Message: openai.ChatCompletionMessage{Role: "assistant", ToolCalls: []openai.ToolCall{{ID: "decision", Type: openai.ToolTypeFunction, Function: openai.FunctionCall{Name: "choose_group_participation", Arguments: p.arguments}}}}}}}, nil
}

func TestParticipationUsesConfiguredDeadlineAndRespectsParent(t *testing.T) {
	cfg := config.GetConfig()
	previous := cfg.GroupDecisionTimeoutMs
	t.Cleanup(func() { cfg.GroupDecisionTimeoutMs = previous })
	cfg.GroupDecisionTimeoutMs = 120000
	for _, boundedParent := range []bool{false, true} {
		ctx := context.Background()
		want := time.Now().Add(120 * time.Second)
		if boundedParent {
			var cancel context.CancelFunc
			want = time.Now().Add(5 * time.Second)
			ctx, cancel = context.WithDeadline(ctx, want)
			defer cancel()
		}
		provider := &participationProvider{arguments: `{"action":"ignore","target_sequence":0,"reason":"继续观察"}`}
		o, _ := llm.NewOrchestrator([]llm.Provider{provider}, nil)
		_, _, err := (&GroupChatManager{}).chooseParticipation(ctx, o, 42, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		if provider.deadline.IsZero() || provider.deadline.Sub(want).Abs() > time.Second {
			t.Fatalf("parent bounded=%v: deadline=%v, want approximately %v", boundedParent, provider.deadline, want)
		}
	}
}

func TestParticipationToolAcceptsOnlyActualHumanTargets(t *testing.T) {
	for _, tc := range []struct {
		name, args             string
		participate, wantError bool
	}{{"silent", `{"participate":false,"target_sequence":0,"reason":"继续观察"}`, false, false}, {"join", `{"participate":true,"target_sequence":1,"reason":"可以接话"}`, true, false}, {"join-with-provider-tail", `{"participate":true,"target_sequence":1,"reason":"可以接话"}</think><｜DSML｜calls><invokename="choose_group_participation">`, true, false}, {"invented", `{"participate":true,"target_sequence":999,"reason":"虚构目标"}`, false, true}, {"self", `{"participate":true,"target_sequence":2,"reason":"自己接自己"}`, false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			provider := &participationProvider{arguments: tc.args}
			o, _ := llm.NewOrchestrator([]llm.Provider{provider}, nil)
			events := []storage.GroupEvent{{Sequence: 1, UserID: 7, Role: "user", Text: "有人聊聊天吗", RawEvent: json.RawMessage(`{"secret_original":"原始协议不进判断提示"}`)}, {Sequence: 2, Role: "assistant", Text: "上一句"}}
			g := &GroupChatManager{}
			target, outcome, err := g.chooseParticipation(context.Background(), o, 42, events, 0)
			if (err != nil) != tc.wantError || outcome.Participate != tc.participate {
				t.Fatal(outcome, err)
			}
			if outcome.Participate && target.Sequence != 1 {
				t.Fatal(target)
			}
			if strings.Contains(provider.request.Messages[1].Content, "secret_original") {
				t.Fatal("full original payload leaked into bounded decision input")
			}
			if len(provider.request.Tools) != 1 {
				t.Fatal("decision tool was not provided")
			}
		})
	}
}

func TestParticipationViewMarksContinuationOfBotThread(t *testing.T) {
	base := time.Date(2026, 12, 3, 11, 58, 0, 0, time.UTC)
	events := []storage.GroupEvent{
		{Sequence: 157, MessageID: 244, UserID: 257930080, Role: "user", At: base.Add(-27 * time.Second), Text: "证明哥德巴赫猜想", SelfID: 3517687394},
		{Sequence: 158, MessageID: 245, UserID: 3517687394, Role: "assistant", At: base.Add(-6 * time.Second), Text: "这个真证不了", SelfID: 3517687394},
		{Sequence: 159, MessageID: 246, UserID: 3517687394, Role: "assistant", At: base.Add(-3 * time.Second), Text: "数学家还没证出来", SelfID: 3517687394},
		{Sequence: 160, MessageID: 247, UserID: 3517687394, Role: "assistant", At: base, Text: "我要能证出来早出名了", SelfID: 3517687394},
		{Sequence: 161, MessageID: 248, UserID: 3467475531, Role: "user", At: base, Text: "确实", SelfID: 3517687394},
		{Sequence: 162, MessageID: 249, UserID: 3467475531, Role: "user", At: base.Add(7 * time.Second), Text: "尝试一下", SelfID: 3517687394},
	}
	view := buildParticipationView(163194527, events)
	if view.BotID != 3517687394 || view.BotRecentTurn == nil {
		t.Fatalf("missing bot turn: %+v", view)
	}
	if !view.CurrentTopicContinues || view.BotRecentTurn.FollowupCount != 2 || view.BotRecentTurn.ResponderCount != 1 {
		t.Fatalf("continuation was not identified: %+v", view.BotRecentTurn)
	}
	if !view.BotRecentTurn.SameThreadFollowupAvailable {
		t.Fatalf("root bot turn should have one continuation budget: %+v", view.BotRecentTurn)
	}
	for _, message := range view.RecentMessages {
		if message.Sequence == 162 && (message.IsSelf || !message.FollowsBotThread) {
			t.Fatalf("candidate was not marked as follow-up: %+v", message)
		}
	}
	if !sameThreadFollowupEligible(163194527, events, events[5], 120) {
		t.Fatal("Goldbach continuation should bypass cross-topic cooldown once")
	}
	if !sameThreadFollowupPending(163194527, events, 159, 120) {
		t.Fatal("pending thread follow-up was not visible before target selection")
	}
}

func TestThreadLinkRequiresTextRelationshipAndBoundedTime(t *testing.T) {
	base := time.Now()
	for _, tt := range []struct {
		text  string
		after time.Duration
		want  bool
	}{{"晚上吃什么", time.Second, false}, {"你刚才说的为什么", 119 * time.Second, true}, {"你刚才说的为什么", 121 * time.Second, false}} {
		events := []storage.GroupEvent{{Sequence: 1, Role: "assistant", Text: "这个数学问题还没有解答", At: base}, {Sequence: 2, Role: "user", Text: tt.text, At: base.Add(tt.after)}}
		view := buildParticipationViewWithWindow(42, events, 300*time.Second)
		if view.RecentMessages[1].FollowsBotThread != tt.want {
			t.Fatal(tt, view)
		}
	}
}

func TestParticipationViewSpendsSameThreadFollowupBudgetAfterContinuation(t *testing.T) {
	base := time.Date(2026, 12, 3, 11, 58, 0, 0, time.UTC)
	events := []storage.GroupEvent{
		{Sequence: 1, MessageID: 1, UserID: 10, Role: "user", At: base, Text: "证明这个试试", SelfID: 99},
		{Sequence: 2, MessageID: 2, UserID: 99, Role: "assistant", At: base.Add(time.Second), Text: "这个证不了", SelfID: 99},
		{Sequence: 3, MessageID: 3, UserID: 10, Role: "user", At: base.Add(3 * time.Second), Text: "确实", SelfID: 99},
		{Sequence: 4, MessageID: 4, UserID: 10, Role: "user", At: base.Add(5 * time.Second), Text: "尝试一下", SelfID: 99},
		{Sequence: 5, MessageID: 5, UserID: 99, Role: "assistant", At: base.Add(7 * time.Second), Text: "那也太难了", SelfID: 99},
		{Sequence: 6, MessageID: 6, UserID: 10, Role: "user", At: base.Add(9 * time.Second), Text: "哈哈", SelfID: 99},
	}
	view := buildParticipationViewWithWindow(42, events, 120*time.Second)
	if view.BotRecentTurn == nil || view.BotRecentTurn.SameThreadFollowupAvailable {
		t.Fatalf("thread budget should already be spent: %+v", view.BotRecentTurn)
	}
	if sameThreadFollowupEligible(42, events, events[5], 120) {
		t.Fatal("spent thread budget must return to cross-topic cooldown")
	}
}

func TestParticipationToolAcceptsActionAndShortReplyHint(t *testing.T) {
	provider := &participationProvider{arguments: `{"action":"join","target_sequence":1,"reply_to":true,"mention_target":false,"max_segments":1,"confidence":0.8,"reason":"延续机器人线程"}`}
	o, _ := llm.NewOrchestrator([]llm.Provider{provider}, nil)
	events := []storage.GroupEvent{{Sequence: 1, UserID: 7, Role: "user", Text: "尝试一下", SelfID: 3517687394}}
	target, outcome, err := (&GroupChatManager{}).chooseParticipation(context.Background(), o, 42, events, 0)
	if err != nil {
		t.Fatal(err)
	}
	if target.Sequence != 1 || !outcome.Participate || outcome.Action != "join" || outcome.MaxSegments != 1 || !outcome.ReplyTo || outcome.MentionTarget {
		t.Fatalf("unexpected action outcome: target=%+v outcome=%+v", target, outcome)
	}
	system := provider.request.Messages[0].Content
	if strings.Contains(system, "submit_chat_reply") || strings.Contains(system, "Character") || !strings.Contains(system, "pending_candidates") {
		t.Fatalf("participation prompt mixed in reply contract or lost candidate boundary: %q", system)
	}
	var view participationView
	if err := json.Unmarshal([]byte(provider.request.Messages[1].Content), &view); err != nil {
		t.Fatal(err)
	}
	if len(view.PendingCandidates) != 1 || view.PendingCandidates[0].Sequence != 1 {
		t.Fatalf("pending candidates were not explicit: %+v", view.PendingCandidates)
	}
}

func TestParticipationCandidatesExcludeAlreadyDecidedMessages(t *testing.T) {
	provider := &participationProvider{arguments: `{"action":"join","target_sequence":2,"reply_to":false,"mention_target":false,"max_segments":1,"reason":"最新问题仍可接话"}`}
	o, _ := llm.NewOrchestrator([]llm.Provider{provider}, nil)
	events := []storage.GroupEvent{
		{Sequence: 1, UserID: 7, Role: "user", Text: "已经判断过的旧消息"},
		{Sequence: 2, UserID: 8, Role: "user", Text: "现在真正待判断的问题"},
	}
	target, outcome, err := (&GroupChatManager{}).chooseParticipation(context.Background(), o, 42, events, 1)
	if err != nil || target.Sequence != 2 || !outcome.Participate {
		t.Fatalf("latest pending candidate was not selected: %+v %+v %v", target, outcome, err)
	}
	var view participationView
	if err := json.Unmarshal([]byte(provider.request.Messages[1].Content), &view); err != nil {
		t.Fatal(err)
	}
	if len(view.PendingCandidates) != 1 || view.PendingCandidates[0].Sequence != 2 {
		t.Fatalf("decided cursor did not isolate candidates: %+v", view.PendingCandidates)
	}
}

func TestParticipationRejectsTargetsAlreadyDecidedBeforeCursor(t *testing.T) {
	provider := &participationProvider{arguments: `{"action":"join","target_sequence":1,"reply_to":false,"mention_target":false,"max_segments":1,"reason":"错误地指向旧消息"}`}
	o, _ := llm.NewOrchestrator([]llm.Provider{provider}, nil)
	events := []storage.GroupEvent{
		{Sequence: 1, UserID: 7, Role: "user", Text: "已经判断过"},
		{Sequence: 2, UserID: 8, Role: "user", Text: "最新候选"},
	}
	_, _, err := (&GroupChatManager{}).chooseParticipation(context.Background(), o, 42, events, 1)
	if err == nil || !strings.Contains(err.Error(), "invalid participation target") {
		t.Fatalf("decided target was accepted: %v", err)
	}
}

func TestAutonomousReplyLimitCanBeDisabled(t *testing.T) {
	if autonomousReplyLimitReached(0, 100000) {
		t.Fatal("zero must disable the autonomous reply limit")
	}
	if !autonomousReplyLimitReached(121, 121) {
		t.Fatal("a configured positive limit must still apply")
	}
}

func TestOneBotSegmentIDsAcceptNumbersAndSignedMessageReferences(t *testing.T) {
	for raw, want := range map[string]string{`123`: "123", `"123"`: "123", `-456`: "-456", `"all"`: "all", `true`: ""} {
		if got := decodeIncomingSegmentValue(json.RawMessage(raw)); got != want {
			t.Fatalf("decode %s = %q", raw, got)
		}
	}
}
