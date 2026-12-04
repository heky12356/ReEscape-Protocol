package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"project-yume/internal/connect"
	"project-yume/internal/model"
)

func TestOneBotForwardResolverExpandsNestedMessagesAndImages(t *testing.T) {
	var mu sync.Mutex
	requested := make([]string, 0, 2)
	resolver := &oneBotForwardResolver{
		idField:      "auto",
		maxDepth:     3,
		maxNodes:     20,
		maxTextChars: 4000,
		call: func(_ context.Context, action string, params any) (model.APIResponse, error) {
			if action != "get_forward_msg" {
				return model.APIResponse{}, fmt.Errorf("unexpected action %q", action)
			}
			values := params.(map[string]any)
			id, _ := values["id"].(string)
			if id == "" {
				id, _ = values["message_id"].(string)
			}
			mu.Lock()
			requested = append(requested, id)
			mu.Unlock()
			switch id {
			case "outer":
				return model.APIResponse{Data: json.RawMessage(`{
					"messages":[{
						"sender":{"nickname":"甲"},
						"message":[
							{"type":"text","data":{"text":"外层正文"}},
							{"type":"image","data":{"url":"https://example.test/a.jpg","file":"a.jpg"}},
							{"type":"forward","data":{"id":"inner"}}
						]
					}]
				}`)}, nil
			case "inner":
				return model.APIResponse{Data: json.RawMessage(`{
					"messages":[{
						"sender":{"card":"乙"},
						"message":[{"type":"text","data":{"text":"内层正文"}}]
					}]
				}`)}, nil
			default:
				return model.APIResponse{}, errors.New("unknown forward id")
			}
		},
	}
	response := model.Response{Message: []model.ReMessage{{
		Type: "forward",
		Data: map[string]json.RawMessage{"id": json.RawMessage(`"outer"`)},
	}}}

	parts := resolver.Expand(context.Background(), response)
	if len(parts) != 2 || parts[0].Type != "image" || parts[1].Type != "text" {
		t.Fatalf("unexpected expanded parts: %+v", parts)
	}
	if parts[0].URL != "https://example.test/a.jpg" {
		t.Fatalf("forward image URL was not preserved: %+v", parts[0])
	}
	for _, want := range []string{"[转发消息]", "1. 甲：", "外层正文", "2. 乙：", "内层正文"} {
		if !strings.Contains(parts[1].Text, want) {
			t.Fatalf("expanded text does not contain %q: %s", want, parts[1].Text)
		}
	}
	if fmt.Sprint(requested) != "[outer inner]" {
		t.Fatalf("unexpected API lookup order: %v", requested)
	}
}

func TestOneBotForwardResolverAutoFallsBackToIDField(t *testing.T) {
	attempts := make([]string, 0, 2)
	resolver := &oneBotForwardResolver{
		idField:      "auto",
		maxDepth:     2,
		maxNodes:     10,
		maxTextChars: 1000,
		call: func(_ context.Context, _ string, params any) (model.APIResponse, error) {
			field := ""
			for _, candidate := range []string{"message_id", "id"} {
				if _, ok := params.(map[string]any)[candidate]; ok {
					field = candidate
					break
				}
			}
			attempts = append(attempts, field)
			if field == "message_id" {
				return model.APIResponse{}, errors.New("message_id unsupported")
			}
			return model.APIResponse{Data: json.RawMessage(`{
				"messages":[{"sender":{"nickname":"发送者"},"message":[{"type":"text","data":{"text":"已展开"}}]}]
			}`)}, nil
		},
	}
	response := model.Response{Message: []model.ReMessage{{
		Type: "forward",
		Data: map[string]json.RawMessage{"message_id": json.RawMessage(`"forward-1"`)},
	}}}

	parts := resolver.Expand(context.Background(), response)
	if fmt.Sprint(attempts) != "[message_id id]" {
		t.Fatalf("unexpected field fallback order: %v", attempts)
	}
	if len(parts) != 1 || parts[0].Type != "text" || !strings.Contains(parts[0].Text, "已展开") {
		t.Fatalf("fallback result was not expanded: %+v", parts)
	}
}

func TestOneBotForwardResolverLimits(t *testing.T) {
	t.Run("depth", func(t *testing.T) {
		parts := newLimitedForwardResolver(t, 1, 20, 1000, func(id string) (string, error) {
			if id != "outer" {
				t.Fatalf("nested forward should be stopped before fetch: %s", id)
			}
			return `{"messages":[{"sender":{"nickname":"甲"},"message":[{"type":"forward","data":{"id":"inner"}}]}]}`, nil
		}).Expand(context.Background(), forwardResponse("outer"))
		if !strings.Contains(parts[0].Text, "嵌套层级已省略") {
			t.Fatalf("depth limit did not produce a placeholder: %s", parts[0].Text)
		}
	})

	t.Run("nodes", func(t *testing.T) {
		parts := newLimitedForwardResolver(t, 3, 1, 1000, func(string) (string, error) {
			return `{"messages":[
				{"sender":{"nickname":"甲"},"message":[{"type":"text","data":{"text":"第一条"}}]},
				{"sender":{"nickname":"乙"},"message":[{"type":"text","data":{"text":"第二条"}}]}
			]}`, nil
		}).Expand(context.Background(), forwardResponse("outer"))
		if !strings.Contains(parts[0].Text, "已达到数量上限") {
			t.Fatalf("node limit did not produce a placeholder: %s", parts[0].Text)
		}
	})

	t.Run("cycle", func(t *testing.T) {
		parts := newLimitedForwardResolver(t, 3, 20, 1000, func(id string) (string, error) {
			if id != "outer" {
				t.Fatalf("cycle should be stopped before second fetch: %s", id)
			}
			return `{"messages":[{"sender":{"nickname":"甲"},"message":[{"type":"forward","data":{"id":"outer"}}]}]}`, nil
		}).Expand(context.Background(), forwardResponse("outer"))
		if !strings.Contains(parts[0].Text, "循环引用") {
			t.Fatalf("cycle was not reported: %s", parts[0].Text)
		}
	})

	t.Run("text", func(t *testing.T) {
		parts := newLimitedForwardResolver(t, 3, 20, 30, func(string) (string, error) {
			return `{"messages":[{"sender":{"nickname":"甲"},"message":[{"type":"text","data":{"text":"abcdefghijklmnopqrstuvwxyz"}}]}]}`, nil
		}).Expand(context.Background(), forwardResponse("outer"))
		if len([]rune(parts[0].Text)) > 30 || !strings.Contains(parts[0].Text, "截断") {
			t.Fatalf("text limit was not enforced: %q", parts[0].Text)
		}
	})

	t.Run("images", func(t *testing.T) {
		segments := make([]map[string]any, 0, maxForwardImages+2)
		for i := 0; i < maxForwardImages+2; i++ {
			segments = append(segments, map[string]any{
				"type": "image",
				"data": map[string]string{"url": fmt.Sprintf("https://example.test/%d.jpg", i)},
			})
		}
		node := map[string]any{
			"sender":  map[string]string{"nickname": "甲"},
			"message": segments,
		}
		data, err := json.Marshal(map[string]any{"messages": []any{node}})
		if err != nil {
			t.Fatal(err)
		}
		parts := newLimitedForwardResolver(t, 3, 20, 4000, func(string) (string, error) {
			return string(data), nil
		}).Expand(context.Background(), forwardResponse("outer"))
		imageCount := 0
		for _, part := range parts {
			if part.Type == "image" {
				imageCount++
			}
		}
		if imageCount != maxForwardImages || !strings.Contains(parts[len(parts)-1].Text, "更多转发图片已省略") {
			t.Fatalf("image limit was not enforced: images=%d parts=%+v", imageCount, parts)
		}
	})
}

func TestOneBotForwardResolverDegradesOnAPIFailure(t *testing.T) {
	resolver := &oneBotForwardResolver{
		idField:      "id",
		maxDepth:     2,
		maxNodes:     10,
		maxTextChars: 1000,
		call: func(context.Context, string, any) (model.APIResponse, error) {
			return model.APIResponse{}, errors.New("OneBot unavailable")
		},
	}
	parts := resolver.Expand(context.Background(), forwardResponse("outer"))
	if len(parts) != 1 || parts[0].Type != "text" || parts[0].Text != "[收到一条转发消息]" {
		t.Fatalf("API failure did not degrade to a placeholder: %+v", parts)
	}
}

type controlledForwardExpander struct {
	started chan int64
	release <-chan struct{}
}

func (e *controlledForwardExpander) Expand(_ context.Context, response model.Response) []model.MessagePart {
	id := int64(0)
	if len(response.Message) > 0 {
		id, _ = strconv.ParseInt(decodeIncomingSegmentValue(response.Message[0].Data["sender_id"]), 10, 64)
	}
	e.started <- id
	<-e.release
	return []model.MessagePart{{Type: "text", Text: fmt.Sprintf("expanded-%d", id)}}
}

func TestForwardDispatcherQueuesBeyondConcurrencyWithoutDropping(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	release := make(chan struct{})
	expander := &controlledForwardExpander{started: make(chan int64, 5), release: release}
	delivered := make(chan model.Msg, 5)
	dispatcher := newForwardDispatcher(
		ctx,
		expander,
		1,
		time.Second,
		func(_ context.Context, msg model.Msg) error {
			delivered <- msg
			return nil
		},
		nil,
	)
	var releaseOnce sync.Once
	releaseAll := func() { releaseOnce.Do(func() { close(release) }) }
	defer func() {
		releaseAll()
		dispatcher.Close()
	}()

	for i := int64(0); i < 5; i++ {
		if !dispatcher.Submit(queuedForwardResponse(i), model.Msg{MessageID: i}) {
			t.Fatalf("message %d was rejected by the queue", i)
		}
	}
	if got := <-expander.started; got != 0 {
		t.Fatalf("first job id = %d", got)
	}
	select {
	case got := <-expander.started:
		t.Fatalf("job %d started while the only worker was busy", got)
	case <-time.After(50 * time.Millisecond):
	}
	releaseAll()

	for i := int64(0); i < 5; i++ {
		select {
		case msg := <-delivered:
			if msg.MessageID != i {
				t.Fatalf("delivery order: got %d, want %d", msg.MessageID, i)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("queued message %d was dropped", i)
		}
	}
}

func TestForwardDispatcherWaitsForOrderWhenLaterMessageIsReady(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	release := make(chan struct{})
	expander := &controlledForwardExpander{started: make(chan int64, 1), release: release}
	delivered := make(chan model.Msg, 2)
	dispatcher := newForwardDispatcher(
		ctx,
		expander,
		1,
		time.Second,
		func(_ context.Context, msg model.Msg) error {
			delivered <- msg
			return nil
		},
		nil,
	)
	var releaseOnce sync.Once
	releaseAll := func() { releaseOnce.Do(func() { close(release) }) }
	defer func() {
		releaseAll()
		dispatcher.Close()
	}()

	if !dispatcher.Submit(queuedForwardResponse(0), model.Msg{MessageID: 0}) {
		t.Fatal("forward message was rejected")
	}
	if !dispatcher.Submit(model.Response{Message: []model.ReMessage{{Type: "text", Data: map[string]json.RawMessage{"text": json.RawMessage(`"normal"`)}}}}, model.Msg{MessageID: 1}) {
		t.Fatal("normal message was rejected")
	}
	if got := <-expander.started; got != 0 {
		t.Fatalf("first job id = %d", got)
	}
	select {
	case msg := <-delivered:
		t.Fatalf("later message passed the pending forward: %+v", msg)
	case <-time.After(50 * time.Millisecond):
	}
	releaseAll()
	for want := int64(0); want < 2; want++ {
		select {
		case msg := <-delivered:
			if msg.MessageID != want {
				t.Fatalf("delivery order: got %d, want %d", msg.MessageID, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("delivery %d did not arrive", want)
		}
	}
}

type timeoutProbeExpander struct {
	started atomic.Int32
	release chan struct{}
	probe   chan error
}

func (e *timeoutProbeExpander) Expand(ctx context.Context, _ model.Response) []model.MessagePart {
	index := e.started.Add(1)
	if index == 1 {
		<-e.release
	} else {
		e.probe <- ctx.Err()
	}
	return []model.MessagePart{{Type: "text", Text: "expanded"}}
}

func TestForwardTimeoutStartsAfterQueuedJobReachesWorker(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	expander := &timeoutProbeExpander{
		release: make(chan struct{}),
		probe:   make(chan error, 1),
	}
	dispatcher := newForwardDispatcher(
		ctx,
		expander,
		1,
		40*time.Millisecond,
		func(context.Context, model.Msg) error { return nil },
		nil,
	)
	var releaseOnce sync.Once
	releaseAll := func() { releaseOnce.Do(func() { close(expander.release) }) }
	defer func() {
		releaseAll()
		dispatcher.Close()
	}()
	if !dispatcher.Submit(queuedForwardResponse(0), model.Msg{MessageID: 0}) {
		t.Fatal("first message was rejected")
	}
	if !dispatcher.Submit(queuedForwardResponse(1), model.Msg{MessageID: 1}) {
		t.Fatal("second message was rejected")
	}
	for expander.started.Load() != 1 {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(80 * time.Millisecond)
	releaseAll()
	select {
	case err := <-expander.probe:
		if err != nil {
			t.Fatalf("queued job timed out before a worker started it: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("queued job never reached a worker")
	}
}

func TestReceiverExpandsForwardWhileReadingAPIReceipts(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	keepPeerOpen := make(chan struct{})
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peer, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer peer.Close()
		_ = peer.WriteMessage(websocket.TextMessage, []byte(`{
			"post_type":"message","message_type":"private","user_id":8081,"message_id":100,
			"raw_message":"[CQ:forward,id=outer]",
			"message":[{"type":"forward","data":{"id":"outer"}}]
		}`))
		var request model.Message
		if err := peer.ReadJSON(&request); err != nil {
			t.Error(err)
			return
		}
		if request.Action != "get_forward_msg" {
			t.Errorf("unexpected API action: %s", request.Action)
			return
		}
		if err := peer.WriteJSON(model.APIResponse{
			Status: "ok",
			Echo:   request.Echo,
			Data:   json.RawMessage(`{"messages":[{"sender":{"nickname":"甲"},"message":[{"type":"text","data":{"text":"转发正文"}}]}]}`),
		}); err != nil {
			t.Error(err)
			return
		}
		_ = peer.WriteMessage(websocket.TextMessage, []byte(`{
			"post_type":"message","message_type":"private","user_id":8082,"message_id":101,
			"raw_message":"after-forward",
			"message":[{"type":"text","data":{"text":"after-forward"}}]
		}`))
		<-keepPeerOpen
	}))
	defer server.Close()

	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer connect.Close(conn)
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	resolver := &oneBotForwardResolver{
		idField:      "auto",
		maxDepth:     2,
		maxNodes:     10,
		maxTextChars: 1000,
		call: func(callCtx context.Context, action string, params any) (model.APIResponse, error) {
			return connect.CallAPIContext(callCtx, conn, action, params, connect.APIWriteOptions{Timeout: 2 * time.Second})
		},
	}
	messages := make(chan model.Msg, 2)
	done := make(chan error, 1)
	go func() {
		done <- startMessageReceiver(conn, messages, ctx, messageReceiverOptions{
			forwardExpander:    resolver,
			forwardConcurrency: 1,
			forwardTimeout:     2 * time.Second,
		})
	}()

	first := receiveMessage(t, messages)
	if first.MessageID != 100 || len(first.Parts) != 1 || !strings.Contains(first.Parts[0].Text, "转发正文") {
		t.Fatalf("forward message was not expanded: %+v", first)
	}
	second := receiveMessage(t, messages)
	if second.MessageID != 101 || second.Message != "after-forward" {
		t.Fatalf("receiver did not deliver later message in order: %+v", second)
	}
	close(keepPeerOpen)
	_ = connect.Close(conn)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("receiver did not stop after the peer closed")
	}
}

func newLimitedForwardResolver(
	t *testing.T,
	maxDepth int,
	maxNodes int,
	maxTextChars int,
	fetch func(string) (string, error),
) *oneBotForwardResolver {
	t.Helper()
	return &oneBotForwardResolver{
		idField:      "id",
		maxDepth:     maxDepth,
		maxNodes:     maxNodes,
		maxTextChars: maxTextChars,
		call: func(_ context.Context, _ string, params any) (model.APIResponse, error) {
			id := params.(map[string]any)["id"].(string)
			data, err := fetch(id)
			if err != nil {
				return model.APIResponse{}, err
			}
			return model.APIResponse{Data: json.RawMessage(data)}, nil
		},
	}
}

func forwardResponse(id string) model.Response {
	return model.Response{Message: []model.ReMessage{{
		Type: "forward",
		Data: map[string]json.RawMessage{"id": json.RawMessage(strconv.Quote(id))},
	}}}
}

func queuedForwardResponse(id int64) model.Response {
	return model.Response{Message: []model.ReMessage{{
		Type: "forward",
		Data: map[string]json.RawMessage{
			"id":        json.RawMessage(strconv.Quote(fmt.Sprintf("forward-%d", id))),
			"sender_id": json.RawMessage(strconv.FormatInt(id, 10)),
		},
	}}}
}

func receiveMessage(t *testing.T, messages <-chan model.Msg) model.Msg {
	t.Helper()
	select {
	case msg, ok := <-messages:
		if !ok {
			t.Fatal("message channel closed unexpectedly")
		}
		return msg
	case <-time.After(3 * time.Second):
		t.Fatal("message was not delivered")
	}
	return model.Msg{}
}
