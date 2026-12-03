package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"project-yume/internal/connect"
	"project-yume/internal/model"

	"project-yume/internal/domain/intent"
	"project-yume/internal/state"
)

func TestDeliverReplyEmpty(t *testing.T) {
	result := DeliverReply(context.Background(), nil, DeliveryRequest{Reply: "  "})
	if result.Status != DeliveryResultEmpty || len(result.Items) != 0 {
		t.Fatalf("unexpected empty delivery result: %#v", result)
	}
}

func TestNewMessageCancelsDeliveryDuringFirstSegmentDelay(t *testing.T) {
	sm := state.GetManager()
	sm.ClearAllSessions()
	t.Cleanup(sm.ClearAllSessions)
	sessionID := state.PrivateSessionID(42)
	revision, _ := sm.ReceiveUserMessage(sessionID, "A", time.Now())
	waiting := make(chan struct{}, 1)
	defer setDeliveryDelayFn(func() time.Duration { waiting <- struct{}{}; return time.Hour })()
	done := make(chan DeliveryResult, 1)
	go func() {
		done <- DeliverTurnReply(context.Background(), nil, DeliveryRequest{TurnID: "A", SessionID: sessionID, UserID: 42, UserRevision: revision, Reply: "old"})
	}()
	select {
	case <-waiting:
	case <-time.After(time.Second):
		t.Fatal("delivery did not reach pacing")
	}
	sm.ReceiveUserMessage(sessionID, "B", time.Now())
	select {
	case result := <-done:
		if result.Status != DeliveryResultCancelled || result.FirstCommitted || result.DeliveredContent != "" {
			t.Fatalf("stale reply survived pacing cancellation: %+v", result)
		}
	case <-time.After(time.Second):
		t.Fatal("pacing was not interrupted")
	}
}

func TestWrittenSegmentSurvivesNewMessageWhileOneBotReceiptIsPending(t *testing.T) {
	for _, tc := range []struct {
		name       string
		structured bool
		partial    bool
	}{
		{name: "single"},
		{name: "structured", structured: true, partial: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sm := state.GetManager()
			sm.ClearAllSessions()
			t.Cleanup(sm.ClearAllSessions)
			defer setDeliveryDelayFn(func() time.Duration { return 0 })()
			sessionID := state.PrivateSessionID(42)
			revision, _ := sm.ReceiveUserMessage(sessionID, "A", time.Now())
			written := make(chan model.Message, 2)
			receipt := make(chan struct{})
			upgrader := websocket.Upgrader{}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				peer, err := upgrader.Upgrade(w, r, nil)
				if err != nil {
					return
				}
				defer peer.Close()
				var request model.Message
				if err := peer.ReadJSON(&request); err != nil {
					return
				}
				written <- request
				<-receipt
				_ = peer.WriteJSON(model.APIResponse{Status: "ok", Echo: request.Echo, Data: json.RawMessage(`{"message_id":9001}`)})
				if peer.ReadJSON(&request) == nil {
					written <- request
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
			done := make(chan DeliveryResult, 1)
			go func() {
				request := DeliveryRequest{TurnID: "A", SessionID: sessionID, UserID: 42, UserRevision: revision, Reply: "first"}
				if tc.structured {
					request.Reply = "first\nsecond"
					request.Segments = []DeliverySegment{{Text: "first"}, {Text: "second"}}
				}
				done <- DeliverTurnReply(context.Background(), conn, request)
			}()
			select {
			case <-written:
			case <-time.After(time.Second):
				close(receipt)
				t.Fatal("first segment was not written")
			}
			deadline := time.Now().Add(time.Second)
			for {
				active := sm.GetActiveDelivery(sessionID)
				if active != nil && active.Committed {
					break
				}
				if time.Now().After(deadline) {
					close(receipt)
					t.Fatal("commit was not marked before receipt")
				}
				time.Sleep(time.Millisecond)
			}
			sm.ReceiveUserMessage(sessionID, "B", time.Now())
			close(receipt)
			select {
			case result := <-done:
				wantStatus := DeliveryResultDelivered
				if tc.partial {
					wantStatus = DeliveryResultPartial
				}
				if result.Status != wantStatus || !result.FirstCommitted || result.DeliveredCount != 1 || result.DeliveredContent != "first" || result.Items[0].MessageID != 9001 {
					t.Fatalf("written segment was lost or remainder was sent: %+v", result)
				}
				if wantStatus == DeliveryResultPartial {
					interrupted := sm.GetInterruptedReply(sessionID)
					if interrupted == nil || len(interrupted.DeliveredSegments) != 1 || len(interrupted.UndeliveredSegments) != 1 || interrupted.UndeliveredSegments[0] != "second" {
						t.Fatalf("interrupted reply not preserved: %+v", interrupted)
					}
				}
			case <-time.After(time.Second):
				t.Fatal("receipt was not reconciled after cancellation")
			}
		})
	}
}

func TestDeliveryDistinguishesOneBotRejectionFromMissingReceipt(t *testing.T) {
	for _, test := range []struct {
		name   string
		reject bool
		status string
	}{{"explicit rejection", true, DeliveryResultFailed}, {"connection lost after handoff", false, DeliveryResultDelivered}} {
		t.Run(test.name, func(t *testing.T) {
			sm := state.GetManager()
			sm.ClearAllSessions()
			t.Cleanup(sm.ClearAllSessions)
			defer setDeliveryDelayFn(func() time.Duration { return 0 })()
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
				if test.reject {
					_ = peer.WriteJSON(model.APIResponse{Status: "failed", RetCode: 100, Echo: request.Echo})
					_, _, _ = peer.ReadMessage()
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
						_ = connect.Close(conn)
						return
					}
					connect.DispatchAPIResponse(raw)
				}
			}()
			result := DeliverTurnReply(context.Background(), conn, DeliveryRequest{TurnID: "receipt", SessionID: state.PrivateSessionID(42), UserID: 42, Reply: "submitted"})
			if result.Status != test.status || !result.FirstCommitted {
				t.Fatalf("unexpected handoff result: %+v", result)
			}
			if test.reject && (result.Items[0].Error == "" || result.DeliveredCount != 0) {
				t.Fatalf("OneBot failure was not recorded: %+v", result)
			}
			if !test.reject && (result.DeliveredContent != "submitted" || result.Retryable) {
				t.Fatalf("missing receipt caused lost history or duplicate retry: %+v", result)
			}
		})
	}
}

func TestApplyDeliveryToIntentCompletesOnlyFullDelivery(t *testing.T) {
	sm := state.GetManager()
	sm.ClearAllSessions()
	t.Cleanup(sm.ClearAllSessions)
	now := time.Now()
	item := intent.NewProactiveContact(42, state.PrivateSessionID(42), "提醒", now.Add(-time.Minute))
	item.Status = intent.StatusClaimed
	if _, err := sm.IntentStore().Upsert(item); err != nil {
		t.Fatal(err)
	}
	if err := ApplyDeliveryToIntent(DeliveryResult{IntentID: item.ID, Status: DeliveryResultPartial}, now); err != nil {
		t.Fatal(err)
	}
	updated, _ := sm.GetIntent(item.ID)
	if updated.Status != intent.StatusDeferred {
		t.Fatalf("partial delivery status = %s, want deferred", updated.Status)
	}
	if updated.RetryCount != 1 || updated.DueAt.Before(now) {
		t.Fatalf("partial delivery retry metadata = %+v", updated)
	}
	if err := ApplyDeliveryToIntent(DeliveryResult{IntentID: item.ID, Status: DeliveryResultDelivered}, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	updated, _ = sm.GetIntent(item.ID)
	if updated.Status != intent.StatusCompleted {
		t.Fatalf("full delivery status = %s, want completed", updated.Status)
	}
}

func TestApplyDeliveryToIntentPausesAfterRetryLimit(t *testing.T) {
	sm := state.GetManager()
	sm.ClearAllSessions()
	t.Cleanup(sm.ClearAllSessions)
	now := time.Now()
	item := intent.NewProactiveContact(42, state.PrivateSessionID(42), "提醒", now.Add(-time.Minute))
	item.Status = intent.StatusClaimed
	item.MaxRetries = 1
	if _, err := sm.IntentStore().Upsert(item); err != nil {
		t.Fatal(err)
	}
	if err := ApplyDeliveryToIntent(DeliveryResult{IntentID: item.ID, Status: DeliveryResultFailed, Error: "offline"}, now); err != nil {
		t.Fatal(err)
	}
	updated, _ := sm.GetIntent(item.ID)
	if updated.Status != intent.StatusPaused || updated.RetryCount != 1 || updated.LastDeliveryError != "offline" {
		t.Fatalf("retry exhaustion metadata = %+v", updated)
	}
}

func TestDeliverReplyCancelledBeforeFirstItem(t *testing.T) {
	cancel := make(chan struct{})
	close(cancel)
	result := DeliverReply(context.Background(), nil, DeliveryRequest{
		Reply: "第一句\n第二句",
		Segments: []DeliverySegment{
			{Text: "第一句"},
			{Text: "第二句"},
		},
		Cancel: cancel,
	})
	if result.Status != DeliveryResultCancelled || result.FirstCommitted {
		t.Fatalf("unexpected cancelled delivery result: %#v", result)
	}
	if len(result.Items) != 2 || result.Items[0].Status != DeliveryCancelled || result.Items[1].Status != DeliveryCancelled {
		t.Fatalf("expected all items cancelled: %#v", result.Items)
	}
}

func TestDeliverReplyPreservesIntentAssociations(t *testing.T) {
	result := DeliverReply(context.Background(), nil, DeliveryRequest{
		TurnID: "turn-1", SourceTurnID: "source-1", SessionID: "private:42", UserID: 42,
		IntentID: "intent-1", OpenLoopID: "loop-1", Reply: " ",
	})
	if result.Status != DeliveryResultEmpty {
		t.Fatalf("unexpected status: %#v", result)
	}
	if result.IntentID != "intent-1" || result.OpenLoopID != "loop-1" || result.SourceTurnID != "source-1" {
		t.Fatalf("delivery associations were lost: %#v", result)
	}
}
