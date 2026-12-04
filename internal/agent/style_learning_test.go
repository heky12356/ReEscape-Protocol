package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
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
	mu              sync.Mutex
	requests        []openai.ChatCompletionRequest
	broken          bool
	observerStarted chan struct{}
	observerRelease chan struct{}
}

func (p *runtimeStyleProvider) Name() string { return "runtime-style-test" }
func (p *runtimeStyleProvider) Complete(ctx context.Context, req openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
	requestNumber := p.recordRequest(req)
	content := "好耶，我们慢慢聊。"
	if req.Model == "observe" {
		if p.observerStarted != nil {
			select {
			case p.observerStarted <- struct{}{}:
			default:
			}
		}
		if p.observerRelease != nil {
			select {
			case <-ctx.Done():
				return openai.ChatCompletionResponse{}, ctx.Err()
			case <-p.observerRelease:
			}
		}
		var input struct {
			Current string `json:"current_user"`
		}
		if err := json.Unmarshal([]byte(req.Messages[1].Content), &input); err != nil {
			return openai.ChatCompletionResponse{}, err
		}
		data, _ := json.Marshal(map[string]any{"signals": []memory.StyleSignal{{Kind: "observation", Key: "casual", Dimension: "tone", Rule: "自然轻松地用短句交流", Source: input.Current, Confidence: .95}}})
		content = string(data)
		if p.isBroken() {
			content = "invalid json"
		}
	} else {
		arguments, _ := json.Marshal(map[string]any{"segments": []map[string]string{{"text": content}}})
		return openai.ChatCompletionResponse{Choices: []openai.ChatCompletionChoice{{Message: openai.ChatCompletionMessage{
			Role: "assistant", ToolCalls: []openai.ToolCall{{ID: fmt.Sprintf("reply-%d", requestNumber), Type: openai.ToolTypeFunction,
				Function: openai.FunctionCall{Name: SubmitChatReplyToolName, Arguments: string(arguments)}}},
		}}}}, nil
	}
	return openai.ChatCompletionResponse{Choices: []openai.ChatCompletionChoice{{Message: openai.ChatCompletionMessage{Role: "assistant", Content: content}, FinishReason: openai.FinishReasonStop}}}, nil
}

func (p *runtimeStyleProvider) recordRequest(req openai.ChatCompletionRequest) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.requests = append(p.requests, req)
	return len(p.requests)
}

func (p *runtimeStyleProvider) requestsSnapshot() []openai.ChatCompletionRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]openai.ChatCompletionRequest(nil), p.requests...)
}

func (p *runtimeStyleProvider) isBroken() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.broken
}

func (p *runtimeStyleProvider) setBroken(broken bool) {
	p.mu.Lock()
	p.broken = broken
	p.mu.Unlock()
}

func TestRuntimeReplyDoesNotWaitForStyleObservation(t *testing.T) {
	cfg := config.GetConfig()
	old := *cfg
	t.Cleanup(func() { *cfg = old })
	cfg.EnableStyleLearning, cfg.EnableStyleObservation = true, true
	cfg.EnableSkills, cfg.EnableEmotionalMemory = false, false
	cfg.Character = "runtime-nonblocking-style"
	cfg.ContextWindowTokens, cfg.ContextSummaryTokens, cfg.AiMaxTokens = 32768, 256, 256
	cfg.ContextCompactRatio = .8
	sm := state.GetManager()
	sm.ClearAllSessions()
	t.Cleanup(sm.ClearAllSessions)

	started := make(chan struct{}, 1)
	release := make(chan struct{})
	provider := &runtimeStyleProvider{observerStarted: started, observerRelease: release}
	o, err := llm.NewOrchestrator([]llm.Provider{provider}, map[llm.Task]string{llm.TaskMemory: "observe", llm.TaskReply: "reply"})
	if err != nil {
		t.Fatal(err)
	}
	runtime := NewRuntimeWithOrchestrator(tools.NewRegistry(), nil, Budget{MaxSteps: 1, TotalTimeout: time.Second}, o)
	sessionID := fmt.Sprintf("runtime-nonblocking-style-%d", time.Now().UnixNano())
	turn := NewTurnContext(TurnInput{RequestID: "nonblocking-" + sessionID, UserID: 887801, SessionID: sessionID, Message: "今天也不错"})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	var releaseOnce sync.Once
	releaseObserver := func() {
		releaseOnce.Do(func() { close(release) })
	}
	t.Cleanup(func() {
		cancel()
		releaseObserver()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Errorf("foreground turn did not stop during cleanup")
		}
		runtime.Close()
	})
	go func() {
		result, err := runtime.RunTurn(ctx, turn)
		if err == nil && !result.ShouldSend {
			err = fmt.Errorf("reply was not generated")
		}
		done <- err
		close(done)
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("style observation did not start")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(300 * time.Millisecond):
		t.Fatal("reply waited for the background style observer")
	}
	releaseObserver()
	runtime.WaitBackground()
}

func TestRuntimeDefersStyleObservationWithoutBlockingReplies(t *testing.T) {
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
	t.Cleanup(r.Close)
	sid := fmt.Sprintf("runtime-natural-style-%d", time.Now().UnixNano())
	const uid = 887799
	for i := 1; i <= 4; i++ {
		text := fmt.Sprintf("好耶，今天又完成第%d件事", i)
		sm.RecordUserTurn(sid, openai.ChatCompletionMessage{Role: "user", Content: text}, time.Now())
		turn := NewTurnContext(TurnInput{RequestID: fmt.Sprint(i), UserID: uid, SessionID: sid, Message: text})
		result, err := r.RunTurn(context.Background(), turn)
		if err != nil || !result.ShouldSend {
			t.Fatalf("turn failed: %v %+v", err, result)
		}
		r.WaitBackground()
		requests := p.requestsSnapshot()
		var last openai.ChatCompletionRequest
		for i := len(requests) - 1; i >= 0; i-- {
			if requests[i].Model != "observe" {
				last = requests[i]
				break
			}
		}
		var contents string
		for _, msg := range last.Messages {
			contents += msg.Content
		}
		if strings.Contains(contents, "自然轻松地用短句交流") != (i == 4) {
			styles, _, _ := memory.GetStyleManager().AnalysisSnapshot(cfg.Character, uid, sid, fmt.Sprintf("peek-%d", i))
			t.Fatalf("recall promotion boundary wrong at turn %d; styles=%+v lastModel=%q used=%v contents=%q", i, styles, last.Model, turn.UsedStyleIDs(), contents)
		}
		if (len(turn.UsedStyleIDs()) > 0) != (i == 4) {
			t.Fatal("used rules not captured")
		}
		sm.RecordAssistantTurn(sid, result.FinalReply.Content, time.Now(), false)
	}
	if requests := p.requestsSnapshot(); len(requests) != 8 {
		t.Fatalf("expected one observation and one reply per turn, got %d", len(requests))
	}
	p.setBroken(true)
	turn := NewTurnContext(TurnInput{RequestID: "failed-observer", UserID: uid, SessionID: sid, Message: "今天也不错"})
	if result, err := r.RunTurn(context.Background(), turn); err != nil || !result.ShouldSend {
		t.Fatalf("observer failure broke reply: %v", err)
	}
	r.WaitBackground()
	before := len(p.requestsSnapshot())
	proactive := NewTurnContext(TurnInput{RequestID: "proactive", UserID: uid, SessionID: sid, Trigger: TriggerProactive, Actor: ActorScheduler})
	if _, err := r.RunTurn(context.Background(), proactive); err != nil {
		t.Fatal(err)
	}
	if len(p.requestsSnapshot()) != before+1 {
		t.Fatal("proactive output was treated as new observation")
	}
}
