package agent

import (
	"context"
	"encoding/json"
	"fmt"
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

type runtimeStyleProvider struct {
	requests []openai.ChatCompletionRequest
	broken   bool
}

func (p *runtimeStyleProvider) Name() string { return "runtime-style-test" }
func (p *runtimeStyleProvider) Complete(_ context.Context, req openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
	p.requests = append(p.requests, req)
	content := "好耶，我们慢慢聊。"
	if req.Model == "observe" {
		var input struct {
			Current string `json:"current_user"`
		}
		if err := json.Unmarshal([]byte(req.Messages[1].Content), &input); err != nil {
			return openai.ChatCompletionResponse{}, err
		}
		data, _ := json.Marshal(map[string]any{"signals": []memory.StyleSignal{{Kind: "observation", Key: "casual", Dimension: "tone", Rule: "自然轻松地用短句交流", Source: input.Current, Confidence: .95}}})
		content = string(data)
		if p.broken {
			content = "invalid json"
		}
	} else {
		arguments, _ := json.Marshal(map[string]any{"segments": []map[string]string{{"text": content}}})
		return openai.ChatCompletionResponse{Choices: []openai.ChatCompletionChoice{{Message: openai.ChatCompletionMessage{
			Role: "assistant", ToolCalls: []openai.ToolCall{{ID: fmt.Sprintf("reply-%d", len(p.requests)), Type: openai.ToolTypeFunction,
				Function: openai.FunctionCall{Name: SubmitChatReplyToolName, Arguments: string(arguments)}}},
		}}}}, nil
	}
	return openai.ChatCompletionResponse{Choices: []openai.ChatCompletionChoice{{Message: openai.ChatCompletionMessage{Role: "assistant", Content: content}, FinishReason: openai.FinishReasonStop}}}, nil
}

func TestRuntimeObservesBeforeRecallAndObserverFailureStillReplies(t *testing.T) {
	cfg := config.GetConfig()
	old := *cfg
	t.Cleanup(func() { *cfg = old })
	cfg.EnableStyleLearning, cfg.EnableStyleObservation = true, true
	cfg.EnableSkills, cfg.EnableEmotionalMemory = false, false
	cfg.Character = "runtime-natural-style"
	cfg.ContextWindowTokens, cfg.ContextSummaryTokens, cfg.AiMaxTokens = 32768, 256, 256
	cfg.ContextCompactRatio = .8
	sm := state.GetManager()
	sm.ClearAllSessions()
	t.Cleanup(sm.ClearAllSessions)
	p := &runtimeStyleProvider{}
	o, err := llm.NewOrchestrator([]llm.Provider{p}, map[llm.Task]string{llm.TaskMemory: "observe", llm.TaskReply: "reply"})
	if err != nil {
		t.Fatal(err)
	}
	r := NewRuntimeWithOrchestrator(tools.NewRegistry(), nil, Budget{MaxSteps: 1, TotalTimeout: time.Second * 5}, o)
	const sid = "runtime-natural-style"
	const uid = 887799
	for i := 1; i <= 3; i++ {
		text := fmt.Sprintf("好耶，今天又完成第%d件事", i)
		sm.RecordUserTurn(sid, openai.ChatCompletionMessage{Role: "user", Content: text}, time.Now())
		turn := NewTurnContext(TurnInput{RequestID: fmt.Sprint(i), UserID: uid, SessionID: sid, Message: text})
		result, err := r.RunTurn(context.Background(), turn)
		if err != nil || !result.ShouldSend {
			t.Fatalf("turn failed: %v %+v", err, result)
		}
		last := p.requests[len(p.requests)-1]
		var contents string
		for _, msg := range last.Messages {
			contents += msg.Content
		}
		if strings.Contains(contents, "自然轻松地用短句交流") != (i == 3) {
			t.Fatalf("recall promotion boundary wrong at turn %d", i)
		}
		if (len(turn.UsedStyleIDs()) > 0) != (i == 3) {
			t.Fatal("used rules not captured")
		}
		sm.RecordAssistantTurn(sid, result.FinalReply.Content, time.Now(), false)
	}
	if len(p.requests) != 6 {
		t.Fatalf("expected one observation and one reply per turn, got %d", len(p.requests))
	}
	p.broken = true
	turn := NewTurnContext(TurnInput{RequestID: "failed-observer", UserID: uid, SessionID: sid, Message: "今天也不错"})
	if result, err := r.RunTurn(context.Background(), turn); err != nil || !result.ShouldSend {
		t.Fatalf("observer failure broke reply: %v", err)
	}
	before := len(p.requests)
	proactive := NewTurnContext(TurnInput{RequestID: "proactive", UserID: uid, SessionID: sid, Trigger: TriggerProactive, Actor: ActorScheduler})
	if _, err := r.RunTurn(context.Background(), proactive); err != nil {
		t.Fatal(err)
	}
	if len(p.requests) != before+1 {
		t.Fatal("proactive output was treated as new observation")
	}
}
