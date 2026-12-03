package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"project-yume/internal/connect"
	"project-yume/internal/model"

	"github.com/gorilla/websocket"
)

func TestGroupDeliveryUsesGroupActionAndPreservesConfirmedText(t *testing.T) {
	defer setDeliveryDelayFn(func() time.Duration { return 0 })()
	written := make(chan model.Message, 1)
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peer, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer peer.Close()
		var request model.Message
		if peer.ReadJSON(&request) != nil {
			return
		}
		written <- request
		_ = peer.WriteJSON(model.APIResponse{Status: "ok", Echo: request.Echo, Data: json.RawMessage(`{"message_id":-9001}`)})
	}))
	defer server.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer connect.Close(conn)
	go func() {
		for {
			_, raw, err := conn.ReadMessage()
			if err != nil {
				return
			}
			connect.DispatchAPIResponse(raw)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	result := DeliverTurnReply(ctx, conn, DeliveryRequest{GroupID: 42, UserID: 7, SessionID: "group:42", TurnID: "group-delivery-test", Reply: "好耶"})
	if result.DeliveredCount != 1 || result.Items[0].MessageID != -9001 || result.Items[0].Content != "好耶" {
		t.Fatalf("wrong group delivery: %+v", result)
	}
	select {
	case request := <-written:
		if request.Action != "send_group_msg" {
			t.Fatal(request.Action)
		}
		data, _ := json.Marshal(request.Params)
		var params map[string]any
		_ = json.Unmarshal(data, &params)
		if params["group_id"] != float64(42) || params["user_id"] != nil {
			t.Fatal(string(data))
		}
	default:
		t.Fatal("no group request sent")
	}
}

func TestGroupDeliveryUsesStructuredReplyAndNativeMentionSegments(t *testing.T) {
	defer setDeliveryDelayFn(func() time.Duration { return 0 })()
	written := make(chan model.Message, 2)
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peer, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer peer.Close()
		for index := 0; index < 2; index++ {
			var request model.Message
			if peer.ReadJSON(&request) != nil {
				return
			}
			written <- request
			_ = peer.WriteJSON(model.APIResponse{
				Status: "ok", Echo: request.Echo,
				Data: json.RawMessage(fmt.Sprintf(`{"message_id":%d}`, 9100+index)),
			})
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
			_, raw, err := conn.ReadMessage()
			if err != nil {
				return
			}
			connect.DispatchAPIResponse(raw)
		}
	}()
	result := DeliverReply(context.Background(), conn, DeliveryRequest{
		GroupID: 42, UserID: 7, Reply: "第一段\n第二段",
		ReplyToMessageID: 9001,
		Segments: []DeliverySegment{
			{Text: "第一段", Mentions: []int64{7}},
			{Text: "第二段"},
		},
	})
	if result.Status != DeliveryResultDelivered || result.DeliveredCount != 2 {
		t.Fatalf("unexpected structured delivery: %+v", result)
	}
	if result.Items[0].ReplyTo != 9001 || len(result.Items[0].Mentions) != 1 || result.Items[1].ReplyTo != 0 {
		t.Fatalf("structured metadata was lost: %+v", result.Items)
	}
	first := <-written
	second := <-written
	var firstParams map[string]any
	firstData, _ := json.Marshal(first.Params)
	if err := json.Unmarshal(firstData, &firstParams); err != nil {
		t.Fatal(err)
	}
	messageSegments, ok := firstParams["message"].([]any)
	if !ok || len(messageSegments) != 3 {
		t.Fatalf("expected reply, at and text segments: %s", firstData)
	}
	replySegment, _ := messageSegments[0].(map[string]any)
	if replySegment["type"] != "reply" {
		t.Fatalf("missing reply segment: %s", firstData)
	}
	atSegment, _ := messageSegments[1].(map[string]any)
	if atSegment["type"] != "at" {
		t.Fatalf("missing at segment: %s", firstData)
	}
	var secondParams map[string]any
	secondData, _ := json.Marshal(second.Params)
	_ = json.Unmarshal(secondData, &secondParams)
	if secondParams["message"] != "第二段" {
		t.Fatalf("reply target or mention leaked into second message: %s", secondData)
	}
}
