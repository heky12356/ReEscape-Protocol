package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	openai "github.com/sashabaranov/go-openai"
	"project-yume/internal/agent"
	"project-yume/internal/config"
	"project-yume/internal/connect"
	"project-yume/internal/handler"
	"project-yume/internal/inbound"
	"project-yume/internal/llm"
	"project-yume/internal/model"
	"project-yume/internal/state"
	"project-yume/internal/tools"
)

type pendingTurnCompletion struct {
	ctx      context.Context
	request  openai.ChatCompletionRequest
	reply    chan string
	returned chan struct{}
}

type controlledTurnProvider struct {
	calls chan *pendingTurnCompletion
	stop  <-chan struct{}
}

func (p *controlledTurnProvider) Name() string { return "controlled-test-provider" }
func (p *controlledTurnProvider) Complete(ctx context.Context, request openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
	if len(request.Messages) > 0 && strings.Contains(request.Messages[0].Content, "群聊发送前审查器") {
		return openai.ChatCompletionResponse{Choices: []openai.ChatCompletionChoice{{Message: openai.ChatCompletionMessage{Role: "assistant", Content: `{"action":"KEEP","reason":"回答当前问题","issues":[],"skill_effects":[]}`}}}}, nil
	}
	call := &pendingTurnCompletion{ctx: ctx, request: request, reply: make(chan string, 1), returned: make(chan struct{})}
	defer close(call.returned)
	p.calls <- call
	// Intentionally ignore the request context to reproduce providers that
	// finish an obsolete request after cancellation and a newer generation.
	select {
	case reply := <-call.reply:
		arguments, _ := json.Marshal(map[string]any{"segments": []map[string]string{{"text": reply}}})
		return openai.ChatCompletionResponse{Choices: []openai.ChatCompletionChoice{{Message: openai.ChatCompletionMessage{
			Role: "assistant", ToolCalls: []openai.ToolCall{{ID: "final-reply", Type: openai.ToolTypeFunction,
				Function: openai.FunctionCall{Name: agent.SubmitChatReplyToolName, Arguments: string(arguments)}}},
		}}}}, nil
	case <-p.stop:
		return openai.ChatCompletionResponse{}, context.Canceled
	}
}

func nextTurnCompletion(t *testing.T, provider *controlledTurnProvider) *pendingTurnCompletion {
	t.Helper()
	select {
	case call := <-provider.calls:
		return call
	case <-time.After(3 * time.Second):
		t.Fatal("latest user message did not start generation")
		return nil
	}
}

func TestProcessorSupersedesLateGenerationsAndRetainsEveryUserMessage(t *testing.T) {
	const userID = 424242
	cfg := config.GetConfig()
	previous := *cfg
	cfg.TargetId = userID
	cfg.EnableStyleObservation = false // This test controls reply generations.
	cfg.EnableReactAgent = true
	cfg.EnableSkills = false
	cfg.EnableEmotionalMemory = false
	cfg.EnableVisionInput = false
	cfg.MessageAggregateMaxMessages = 1
	t.Cleanup(func() { *cfg = previous })
	sm := state.GetManager()
	sm.ClearAllSessions()
	t.Cleanup(sm.ClearAllSessions)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	provider := &controlledTurnProvider{calls: make(chan *pendingTurnCompletion, 10), stop: ctx.Done()}
	orchestrator, err := llm.NewOrchestrator([]llm.Provider{provider}, nil)
	if err != nil {
		t.Fatal(err)
	}
	runtime := agent.NewRuntimeWithOrchestrator(tools.NewRegistry(), nil, agent.Budget{MaxSteps: 1, TotalTimeout: 10 * time.Second}, orchestrator)
	peers := make(chan *websocket.Conn, 1)
	sent := make(chan model.UserMessageParams, 10)
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peer, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer peer.Close()
		peers <- peer
		for {
			var request struct {
				Action string                  `json:"action"`
				Echo   string                  `json:"echo"`
				Params model.UserMessageParams `json:"params"`
			}
			if peer.ReadJSON(&request) != nil {
				return
			}
			if request.Action == "send_private_msg" {
				sent <- request.Params
			}
			if peer.WriteJSON(model.APIResponse{Status: "ok", Echo: request.Echo, Data: json.RawMessage(`{"message_id":999}`)}) != nil {
				return
			}
		}
	}))
	defer server.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	peer := <-peers
	raw, batches := make(chan model.Msg, 100), make(chan model.Msg, 100)
	receiverDone, processorDone, aggregatorDone := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() { defer close(receiverDone); _ = startMessageReceiver(conn, raw, ctx) }()
	go func() { defer close(aggregatorDone); inbound.NewMessageAggregator().Run(ctx, raw, batches) }()
	go func() {
		defer close(processorDone)
		startAgentMessageProcessor(conn, batches, inbound.NewPipeline(inbound.NewDedupeStage(time.Minute), inbound.NewFilterStage(), inbound.NewNormalizeStage()), agent.NewRuntimeHandle(runtime), nil, nil, ctx)
	}()
	defer func() {
		cancel()
		_ = connect.Close(conn)
		for _, done := range []chan struct{}{receiverDone, processorDone, aggregatorDone} {
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Error("message worker did not stop")
			}
		}
	}()
	sendUser := func(id int64, text string) {
		t.Helper()
		if err := peer.WriteJSON(map[string]any{"post_type": "message", "message_type": "private", "user_id": userID, "message_id": id, "raw_message": text, "time": time.Now().Unix()}); err != nil {
			t.Fatal(err)
		}
	}
	sendUser(101, "user-A-unique")
	a := nextTurnCompletion(t, provider)
	sendUser(102, "user-B-unique")
	b := nextTurnCompletion(t, provider)
	if a.ctx.Err() == nil {
		t.Fatal("B did not cancel A before A returned")
	}
	sendUser(103, "user-C-unique")
	c := nextTurnCompletion(t, provider)
	if b.ctx.Err() == nil {
		t.Fatal("C did not cancel B")
	}
	var prompt strings.Builder
	for _, message := range c.request.Messages {
		prompt.WriteString(message.Content)
		prompt.WriteByte('\n')
	}
	for _, text := range []string{"user-A-unique", "user-B-unique", "user-C-unique"} {
		if !strings.Contains(prompt.String(), text) {
			t.Fatalf("latest prompt lost %q", text)
		}
	}
	// Obsolete results return before the latest reply; neither may be sent.
	a.reply <- "obsolete-A"
	b.reply <- "obsolete-B"
	<-a.returned
	<-b.returned
	sendUser(103, "user-C-unique") // replay must not invalidate C
	c.reply <- "latest-C"
	select {
	case result := <-sent:
		if result.Message != "latest-C" {
			t.Fatalf("obsolete reply was sent: %+v", result)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("latest reply was not delivered")
	}
	sessionID := state.PrivateSessionID(userID)
	deadline := time.Now().Add(2 * time.Second)
	for sm.HasPendingOrRunningUserTurn(sessionID) && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	conversation := sm.GetConversation(sessionID)
	if len(conversation) != 4 {
		t.Fatalf("history contains duplicated users or obsolete assistants: %+v", conversation)
	}
	for i, text := range []string{"user-A-unique", "user-B-unique", "user-C-unique", "latest-C"} {
		if conversation[i].Content != text {
			t.Fatalf("history[%d] = %+v", i, conversation[i])
		}
	}
	select {
	case extra := <-sent:
		t.Fatalf("extra reply was sent: %+v", extra)
	default:
	}
}

func TestAdmittedPrivateSessionsGenerateConcurrently(t *testing.T) {
	cfg := config.GetConfig()
	previous := *cfg
	cfg.EnableStyleObservation = false
	cfg.EnableReactAgent = true
	cfg.EnableSkills = false
	cfg.EnableEmotionalMemory = false
	cfg.EnableVisionInput = false
	t.Cleanup(func() { *cfg = previous })
	sm := state.GetManager()
	sm.ClearAllSessions()
	t.Cleanup(sm.ClearAllSessions)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	provider := &controlledTurnProvider{calls: make(chan *pendingTurnCompletion, 4), stop: ctx.Done()}
	orchestrator, err := llm.NewOrchestrator([]llm.Provider{provider}, nil)
	if err != nil {
		t.Fatal(err)
	}
	runtime := agent.NewRuntimeWithOrchestrator(tools.NewRegistry(), nil, agent.Budget{MaxSteps: 1, TotalTimeout: 10 * time.Second}, orchestrator)
	handle := agent.NewRuntimeHandle(runtime)
	now := time.Now()

	var workers sync.WaitGroup
	for index, item := range []struct {
		userID  int64
		message string
	}{
		{userID: 7001, message: "private-session-A"},
		{userID: 7002, message: "private-session-B"},
	} {
		msg := model.Msg{User_id: item.userID, Type: 1, MessageID: int64(index + 1), Message: item.message, Time: now.Unix()}
		messageCtx := handler.MessageContext{
			RequestID: buildMessageRequestID(msg.MessageID),
			SessionID: state.BuildSessionID(msg.User_id, 0, msg.Type),
			UserID:    msg.User_id, ChatType: msg.Type, MessageID: msg.MessageID,
			MessageIDs: []int64{msg.MessageID}, RawSegments: []string{msg.Message},
			RawSegmentTimes: []int64{msg.Time}, SegmentCount: 1, Message: msg.Message,
			RawMessage: msg.Message, ReceivedAt: now, StartedAt: now, EndedAt: now,
		}
		admitAgentMessage(ctx, msg, &messageCtx, nil, nil)
		workers.Add(1)
		go func(message model.Msg, admitted handler.MessageContext) {
			defer workers.Done()
			runAdmittedAgentMessage(ctx, nil, message, admitted, handle, nil, nil)
		}(msg, messageCtx)
	}

	first := nextTurnCompletion(t, provider)
	second := nextTurnCompletion(t, provider)
	var combined strings.Builder
	for _, call := range []*pendingTurnCompletion{first, second} {
		for _, message := range call.request.Messages {
			combined.WriteString(message.Content)
			combined.WriteByte('\n')
		}
	}
	for _, text := range []string{"private-session-A", "private-session-B"} {
		if !strings.Contains(combined.String(), text) {
			t.Fatalf("concurrent generation lost %q", text)
		}
	}

	cancel()
	done := make(chan struct{})
	go func() {
		workers.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("session workers did not stop after cancellation")
	}
}
