package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"project-yume/internal/config"
	"project-yume/internal/connect"
	"project-yume/internal/model"
	"project-yume/internal/state"
)

func TestReceiverSeparatesAPIResponsesAndNonMessageEvents(t *testing.T) {
	const targetID = 919191
	cfg := config.GetConfig()
	previousTarget := cfg.TargetId
	cfg.TargetId = targetID
	t.Cleanup(func() { cfg.TargetId = previousTarget })
	sessionID := state.PrivateSessionID(targetID)
	manager := state.GetManager()
	deliveryCtx, cancelDelivery, _ := manager.BeginActiveDelivery(context.Background(), sessionID, "receiver-test", "receiver-test")
	defer cancelDelivery()
	defer manager.EndActiveDelivery(sessionID, "receiver-test")

	releaseMessage := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peer, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer peer.Close()
		var request model.Message
		if err := peer.ReadJSON(&request); err != nil {
			return
		}
		for _, payload := range []string{
			`{"post_type":"meta_event","meta_event_type":"lifecycle"}`,
			`{"post_type":"meta_event","meta_event_type":"heartbeat","status":{"online":false,"good":false}}`,
			`{"post_type":"notice","notice_type":"notify","user_id":919191}`,
			`{"post_type":"request","request_type":"friend","user_id":919191}`,
			`{"post_type":"message_sent","message_type":"private","user_id":919191,"raw_message":"self echo"}`,
			`{"post_type":"message","message_type":"private","self_id":919191,"user_id":919191,"raw_message":"self message"}`,
			`{"status":"ok","retcode":0,"echo":"unmatched"}`,
		} {
			if err := peer.WriteMessage(websocket.TextMessage, []byte(payload)); err != nil {
				return
			}
		}
		_ = peer.WriteJSON(model.APIResponse{Status: "ok", Echo: request.Echo})
		_ = peer.WriteMessage(websocket.TextMessage, []byte(`{"post_type":"message","message_type":"private","user_id":919192,"message_id":1,"raw_message":"marker","message":[{"type":"text","data":{"text":"marker"}}]}`))
		select {
		case <-releaseMessage:
		case <-ctx.Done():
			return
		}
		_ = peer.WriteMessage(websocket.TextMessage, []byte(`{"post_type":"message","message_type":"private","user_id":919191,"message_id":2,"raw_message":"[CQ:image,file=test.jpg]","message":[{"type":"image","data":{"file":"test.jpg","url":"https://example.test/image.jpg","file_size":123}}]}`))
		_, _, _ = peer.ReadMessage()
	}))
	defer func() { cancel(); server.Close() }()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer connect.Close(conn)
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	messages := make(chan model.Msg, 10)
	heartbeats := make(chan model.Response, 1)
	done := make(chan error, 1)
	go func() {
		done <- startMessageReceiver(conn, messages, ctx, messageReceiverOptions{
			oneBotHealthObserver: func(_ context.Context, response model.Response) {
				if response.Meta_event_type == "heartbeat" {
					heartbeats <- response
				}
			},
		})
	}()
	if _, err := connect.CallAPI(conn, "get_status", nil); err != nil {
		t.Fatalf("API response was not dispatched: %v", err)
	}
	select {
	case msg := <-messages:
		if msg.User_id != 919192 || msg.Message != "marker" {
			t.Fatalf("non-message event leaked into pipeline: %+v", msg)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("text message was not received")
	}
	select {
	case heartbeat := <-heartbeats:
		if heartbeat.Status == nil || heartbeat.Status.Online || heartbeat.Status.Good {
			t.Fatalf("heartbeat health status was not decoded: %+v", heartbeat)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("heartbeat observer was not called")
	}
	if deliveryCtx.Err() != nil {
		t.Fatal("notice or self-sent event cancelled the active delivery")
	}
	close(releaseMessage)
	select {
	case msg := <-messages:
		if msg.User_id != targetID || len(msg.Parts) != 1 || msg.Parts[0].URL != "https://example.test/image.jpg" {
			t.Fatalf("image message was not normalized: %+v", msg)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("image message was not received")
	}
	if deliveryCtx.Err() == nil {
		t.Fatal("incoming user message did not cancel active delivery")
	}
	_ = connect.Close(conn)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("receiver did not stop after disconnect")
	}
	if msg, ok := <-messages; ok {
		t.Fatalf("unexpected additional message: %+v", msg)
	}
}

func TestBuildIncomingMessagePartsAcceptsMixedImageDataTypes(t *testing.T) {
	var response model.Response

	const payload = `{
		"message": [{
			"type": "image",
			"data": {
				"file": "E1F85A362A512787A2D300063B043221.jpg",
				"sub_type": 1,
				"url": "https://example.com/image.jpg",
				"file_size": 11727
			}
		}]
	}`

	if err := json.Unmarshal([]byte(payload), &response); err != nil {
		t.Fatalf("unmarshal mixed image data: %v", err)
	}

	parts := buildIncomingMessageParts(response)
	if len(parts) != 1 {
		t.Fatalf("expected one image part, got %d", len(parts))
	}
	if parts[0].Type != "image" {
		t.Fatalf("expected image part, got %q", parts[0].Type)
	}
	if parts[0].File != "E1F85A362A512787A2D300063B043221.jpg" {
		t.Errorf("unexpected image file: %q", parts[0].File)
	}
	if parts[0].URL != "https://example.com/image.jpg" {
		t.Errorf("unexpected image URL: %q", parts[0].URL)
	}
}
