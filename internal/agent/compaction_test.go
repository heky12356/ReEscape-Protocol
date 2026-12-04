package agent

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	openai "github.com/sashabaranov/go-openai"
	"project-yume/internal/config"
	"project-yume/internal/llm"
	"project-yume/internal/memory"
	"project-yume/internal/state"
	"project-yume/internal/tools"
)

type compactionProvider struct {
	requests      []openai.ChatCompletionRequest
	err           error
	finish        openai.FinishReason
	finishReasons []openai.FinishReason
	failAfter     int
}

func (p *compactionProvider) Name() string { return "compaction-test" }
func (p *compactionProvider) Complete(_ context.Context, request openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
	p.requests = append(p.requests, request)
	if p.failAfter > 0 && len(p.requests) > p.failAfter {
		return openai.ChatCompletionResponse{}, errors.New("later chunk failed")
	}
	if p.err != nil {
		return openai.ChatCompletionResponse{}, p.err
	}
	finish := p.finish
	if index := len(p.requests) - 1; index < len(p.finishReasons) {
		finish = p.finishReasons[index]
	}
	return openai.ChatCompletionResponse{Choices: []openai.ChatCompletionChoice{{Message: openai.ChatCompletionMessage{Role: "assistant", Content: "保留事实：用户名字是小鱼。"}, FinishReason: finish}}}, nil
}

func setupCompactionTest(t *testing.T) (*Runtime, *compactionProvider) {
	t.Helper()
	cfg := config.GetConfig()
	previous := *cfg
	t.Cleanup(func() { *cfg = previous })
	cfg.ContextWindowTokens = 32768
	cfg.ContextCompactRatio = .8
	cfg.ContextSummaryTokens = 256
	cfg.ContextRecentTurns = 2
	cfg.AiMaxTokens = 500
	cfg.EnableSkills = false
	cfg.EnableEmotionalMemory = false
	cfg.EnableStyleLearning = true
	cfg.Character = "compaction-test"
	sm := state.GetManager()
	sm.ClearAllSessions()
	t.Cleanup(sm.ClearAllSessions)
	p := &compactionProvider{}
	o, err := llm.NewOrchestrator([]llm.Provider{p}, map[llm.Task]string{llm.TaskMemory: "memory-test", llm.TaskReply: "reply-test"})
	if err != nil {
		t.Fatal(err)
	}
	return NewRuntimeWithOrchestrator(tools.NewRegistry(), nil, Budget{}, o), p
}

func TestCompactionResumesCheckpointsAndReinjectsMemory(t *testing.T) {
	r, p := setupCompactionTest(t)
	cfg := config.GetConfig()
	sm := state.GetManager()
	const sid = "private:919191"
	const uid = 919191
	sm.EnsureSession(sid, uid, 0, 1)
	memory.GetProfileManager().ApplyPatch(uid, memory.ProfilePatch{PreferredTone: "轻松自然"})
	memory.GetStyleManager().Learn(memory.LearnedStyle{Character: cfg.Character, UserID: uid, SessionID: sid, Dimension: "example", Rule: "参考被认可的口吻", Example: "慢慢来呀。", Source: "这个说法我喜欢", SourceKind: "positive_feedback"})
	turn := NewTurnContext(TurnInput{SessionID: sid, UserID: uid, Message: "继续聊聊", ChatType: 1})
	base := estimateRequestTokens(r.buildMessages(turn), nil)
	cfg.ContextWindowTokens = base + 5000
	cfg.ContextCompactRatio = float64(base+1200+cfg.AiMaxTokens) / float64(cfg.ContextWindowTokens)
	appendHistory := func(start, count int) {
		for i := start; i < start+count; i++ {
			sm.RecordUserTurn(sid, openai.ChatCompletionMessage{Role: "user", Content: "archive-" + strings.Repeat("x", 1800)}, time.Now())
			sm.RecordAssistantTurn(sid, strings.Repeat("y", 1800), time.Now(), false)
		}
	}
	appendHistory(0, 8)
	raw := sm.GetConversation(sid)
	messages, err := r.prepareMessages(context.Background(), turn, nil)
	if err != nil {
		t.Fatal(err)
	}
	first := sm.GetWorkingContext(sid)
	if first.Through == 0 || first.Summary == "" || len(p.requests) == 0 {
		t.Fatalf("no checkpoint: %+v", first)
	}
	if !reflect.DeepEqual(raw, sm.GetConversation(sid)) {
		t.Fatal("archive modified")
	}
	joined := ""
	for _, msg := range messages {
		joined += msg.Content
	}
	for _, expected := range []string{"【历史摘要】", "小鱼", "轻松自然", "慢慢来呀。"} {
		if !strings.Contains(joined, expected) {
			t.Fatalf("request lost %q", expected)
		}
	}
	for _, request := range p.requests {
		if request.Model != "memory-test" || len(request.Tools) != 0 {
			t.Fatalf("wrong memory route: %+v", request)
		}
		if strings.Contains(request.Messages[1].Content, "习得表达") || strings.Contains(request.Messages[1].Content, "轻松自然") {
			t.Fatal("retrieval snapshot entered durable compaction")
		}
		if estimateRequestTokens(request.Messages, nil)+cfg.ContextSummaryTokens > cfg.ContextWindowTokens {
			t.Fatal("compaction request exceeded window")
		}
	}
	calls := len(p.requests)
	if _, err := r.prepareMessages(context.Background(), NewTurnContext(TurnInput{SessionID: sid, UserID: uid, Message: "继续聊聊", ChatType: 1}), nil); err != nil {
		t.Fatal(err)
	}
	if len(p.requests) != calls {
		t.Fatal("unchanged checkpoint was summarized again")
	}
	appendHistory(8, 4)
	if _, err := r.prepareMessages(context.Background(), NewTurnContext(TurnInput{SessionID: sid, UserID: uid, Message: "再继续", ChatType: 1}), nil); err != nil {
		t.Fatal(err)
	}
	if sm.GetWorkingContext(sid).Through <= first.Through || len(sm.GetConversation(sid)) != 24 {
		t.Fatal("checkpoint did not advance or archive lost")
	}
	var payload struct {
		Previous string `json:"previous_summary"`
	}
	if err := json.Unmarshal([]byte(p.requests[calls].Messages[1].Content), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Previous != first.Summary {
		t.Fatal("second compaction did not merge previous checkpoint")
	}
}

func TestFailedOrTruncatedCompactionDoesNotAdvanceCursor(t *testing.T) {
	for _, mode := range []string{"error", "truncated"} {
		t.Run(mode, func(t *testing.T) {
			r, p := setupCompactionTest(t)
			cfg := config.GetConfig()
			sm := state.GetManager()
			turn := NewTurnContext(TurnInput{SessionID: "failure", UserID: 929292, Message: "新问题"})
			sm.EnsureSession("failure", 929292, 0, 1)
			base := estimateRequestTokens(r.buildMessages(turn), nil)
			cfg.ContextWindowTokens = base + 4000
			cfg.ContextCompactRatio = float64(base+700) / float64(cfg.ContextWindowTokens)
			for i := 0; i < 5; i++ {
				sm.RecordUserTurn("failure", openai.ChatCompletionMessage{Role: "user", Content: strings.Repeat("a", 1500)}, time.Now())
				sm.RecordAssistantTurn("failure", strings.Repeat("b", 1500), time.Now(), false)
			}
			if mode == "error" {
				p.err = errors.New("provider failed")
			} else {
				p.finish = openai.FinishReasonLength
			}
			raw, checkpoint := sm.WorkingHistory("failure")
			if _, err := r.prepareMessages(context.Background(), turn, nil); err == nil {
				t.Fatal("expected compaction failure")
			}
			if checkpoint != sm.GetWorkingContext("failure") || !reflect.DeepEqual(raw, sm.GetConversation("failure")) {
				t.Fatal("failed compaction changed state")
			}
		})
	}
}

func TestTruncatedCompactionRetriesWithLargerOutputBudget(t *testing.T) {
	r, p := setupCompactionTest(t)
	cfg := config.GetConfig()
	sm := state.GetManager()
	turn := NewTurnContext(TurnInput{SessionID: "retry-summary", UserID: 929293, Message: "继续聊"})
	sm.EnsureSession("retry-summary", 929293, 0, 1)
	base := estimateRequestTokens(r.buildMessages(turn), nil)
	cfg.ContextWindowTokens = base + 4000
	cfg.ContextCompactRatio = float64(base+700) / float64(cfg.ContextWindowTokens)
	for i := 0; i < 5; i++ {
		sm.RecordUserTurn("retry-summary", openai.ChatCompletionMessage{Role: "user", Content: strings.Repeat("a", 1500)}, time.Now())
		sm.RecordAssistantTurn("retry-summary", strings.Repeat("b", 1500), time.Now(), false)
	}
	p.finishReasons = []openai.FinishReason{openai.FinishReasonLength, openai.FinishReasonStop}
	if _, err := r.prepareMessages(context.Background(), turn, nil); err != nil {
		t.Fatal(err)
	}
	if len(p.requests) < 2 {
		t.Fatal("truncated summary was not retried")
	}
	if p.requests[1].MaxTokens <= p.requests[0].MaxTokens || p.requests[1].MaxTokens > maxCompactionRetryTokens {
		t.Fatalf("retry budget = %d after %d", p.requests[1].MaxTokens, p.requests[0].MaxTokens)
	}
}

func TestToolCompactionKeepsCurrentTurnAndBalancedHistory(t *testing.T) {
	r, p := setupCompactionTest(t)
	cfg := config.GetConfig()
	cfg.ContextWindowTokens = 4096
	cfg.ContextCompactRatio = .5
	cfg.AiMaxTokens = 100
	cfg.ContextSummaryTokens = 128
	messages := []openai.ChatCompletionMessage{
		{Role: "system", Content: "stable character"},
		{Role: "user", Content: "current packet with fresh recall"},
		{Role: "assistant", ToolCalls: []openai.ToolCall{{ID: "call-1", Type: openai.ToolTypeFunction, Function: openai.FunctionCall{Name: "read", Arguments: "{}"}}}},
		{Role: "tool", ToolCallID: "call-1", Content: strings.Repeat("z", 7000)},
	}
	result, err := r.compactToolContext(context.Background(), messages, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(result) != 3 || result[0].Content != messages[0].Content || result[1].Content != messages[1].Content || !strings.HasPrefix(result[2].Content, "【本轮工具执行摘要】") {
		t.Fatalf("lost context: %+v", result)
	}
	if err := llm.ValidateToolCallHistory(result); err != nil {
		t.Fatal(err)
	}
	if len(p.requests) != 1 {
		t.Fatal("expected one compaction")
	}
}

func TestFixedPromptOverflowDoesNotDropUserMessage(t *testing.T) {
	r, p := setupCompactionTest(t)
	cfg := config.GetConfig()
	cfg.ContextWindowTokens = 1000
	cfg.AiMaxTokens = 100
	turn := NewTurnContext(TurnInput{SessionID: "overflow", UserID: 939393, Message: strings.Repeat("当前消息", 1000)})
	if _, err := r.prepareMessages(context.Background(), turn, nil); err == nil {
		t.Fatal("expected explicit overflow error")
	}
	if len(p.requests) != 0 {
		t.Fatal("cannot compress fixed prompt/current input")
	}
}

func TestOversizedSourceIsBatchedAndPartialFailureDoesNotCommit(t *testing.T) {
	r, p := setupCompactionTest(t)
	cfg := config.GetConfig()
	sm := state.GetManager()
	turn := NewTurnContext(TurnInput{SessionID: "chunks", UserID: 949494, Message: "当前问题"})
	sm.EnsureSession("chunks", 949494, 0, 1)
	base := estimateRequestTokens(r.buildMessages(turn), nil)
	cfg.ContextWindowTokens = base + 4000
	cfg.ContextCompactRatio = float64(base+1500) / float64(cfg.ContextWindowTokens)
	sm.RecordUserTurn("chunks", openai.ChatCompletionMessage{Role: "user", Content: strings.Repeat("长历史", 6000)}, time.Now())
	sm.RecordAssistantTurn("chunks", "已收到", time.Now(), false)
	sm.RecordUserTurn("chunks", openai.ChatCompletionMessage{Role: "user", Content: "最近的问题"}, time.Now())
	raw, checkpoint := sm.WorkingHistory("chunks")
	p.failAfter = 1
	if _, err := r.prepareMessages(context.Background(), turn, nil); err == nil {
		t.Fatal("expected intermediate chunk failure")
	}
	if len(p.requests) < 2 || checkpoint != sm.GetWorkingContext("chunks") || !reflect.DeepEqual(raw, sm.GetConversation("chunks")) {
		t.Fatal("partial source advanced checkpoint")
	}
	p.requests = nil
	p.failAfter = 0
	if _, err := r.prepareMessages(context.Background(), turn, nil); err != nil {
		t.Fatal(err)
	}
	if len(p.requests) < 2 || sm.GetWorkingContext("chunks").Through == 0 {
		t.Fatal("oversized source not batched")
	}
	for _, request := range p.requests {
		if estimateRequestTokens(request.Messages, nil)+cfg.ContextSummaryTokens > cfg.ContextWindowTokens {
			t.Fatal("chunk exceeded memory window")
		}
	}
}

func TestRunTurnCompactsBeforeReplyRequest(t *testing.T) {
	r, p := setupCompactionTest(t)
	cfg := config.GetConfig()
	sm := state.GetManager()
	cfg.AiReplyModel = "reply-test"
	turn := NewTurnContext(TurnInput{SessionID: "run-compaction", UserID: 959595, Message: "说说之前的事"})
	sm.EnsureSession(turn.SessionID(), turn.UserID(), 0, 1)
	base := estimateRequestTokens(r.buildMessages(turn), nil)
	cfg.ContextWindowTokens = base + 4000
	cfg.ContextCompactRatio = float64(base+1400) / float64(cfg.ContextWindowTokens)
	for i := 0; i < 5; i++ {
		sm.RecordUserTurn(turn.SessionID(), openai.ChatCompletionMessage{Role: "user", Content: strings.Repeat("a", 1800)}, time.Now())
		sm.RecordAssistantTurn(turn.SessionID(), strings.Repeat("b", 1800), time.Now(), false)
	}
	result, err := r.RunTurn(context.Background(), turn)
	if err != nil {
		t.Fatal(err)
	}
	if !result.ShouldSend || len(p.requests) < 2 || p.requests[0].Model != "memory-test" || p.requests[len(p.requests)-1].Model != "reply-test" {
		t.Fatal("compaction/reply routing not connected")
	}
	last := p.requests[len(p.requests)-1]
	if estimateRequestTokens(last.Messages, last.Tools) > requestContextBudget().hard {
		t.Fatal("reply exceeded context window")
	}
}

func TestLegacyPromptRecordsDoNotShiftCursorOrBecomeSystemInstructions(t *testing.T) {
	r, _ := setupCompactionTest(t)
	sm := state.GetManager()
	turn := NewTurnContext(TurnInput{SessionID: "legacy", UserID: 969696, Message: "当前输入"})
	history := []openai.ChatCompletionMessage{{Role: "system", Content: "legacy-system-marker"}, {Role: "user", Content: "历史用户"}, {Role: "assistant", Content: "历史回复"}, {Role: "user", Content: "最近用户"}, {Role: "assistant", Content: "最近回复"}}
	sm.SetConversation("legacy", history)
	messages := r.buildMessages(turn)
	for _, msg := range messages {
		if strings.Contains(msg.Content, "legacy-system-marker") {
			t.Fatal("legacy system record replayed")
		}
	}
	if recentHistoryStart(history, 1) != 3 {
		t.Fatal("recent cursor not measured in raw messages")
	}
}
