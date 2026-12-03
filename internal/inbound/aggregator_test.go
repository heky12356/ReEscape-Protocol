package inbound

import (
	"context"
	"testing"
	"time"

	"project-yume/internal/config"
	"project-yume/internal/model"
	"project-yume/internal/state"
)

func TestAggregatorMarksPendingUserTurnForTargetMessage(t *testing.T) {
	sm := state.GetManager()
	sm.ClearAllSessions()
	t.Cleanup(sm.ClearAllSessions)

	cfg := config.GetConfig()
	oldTargetID := cfg.TargetId
	t.Cleanup(func() {
		cfg.TargetId = oldTargetID
	})
	cfg.TargetId = 42

	msgTime := time.Date(2026, 8, 3, 10, 0, 0, 0, time.UTC)
	msg := model.Msg{
		Message:   "hello",
		User_id:   42,
		MessageID: 1001,
		Time:      msgTime.Unix(),
		Type:      1,
	}

	aggregator := NewMessageAggregator()
	out := make(chan model.Msg, 1)
	aggregator.handleMessage(context.Background(), msg, out)

	sessionID := state.BuildSessionID(msg.User_id, msg.Group_id, msg.Type)
	if !sm.HasPendingOrRunningUserTurn(sessionID) {
		t.Fatalf("expected aggregator to mark pending user turn")
	}
}

func TestAggregatorDoesNotMarkPendingForNonTargetMessage(t *testing.T) {
	sm := state.GetManager()
	sm.ClearAllSessions()
	t.Cleanup(sm.ClearAllSessions)

	cfg := config.GetConfig()
	oldTargetID := cfg.TargetId
	t.Cleanup(func() {
		cfg.TargetId = oldTargetID
	})
	cfg.TargetId = 42

	msg := model.Msg{
		Message:   "hello",
		User_id:   99,
		MessageID: 1001,
		Time:      time.Date(2026, 8, 3, 10, 0, 0, 0, time.UTC).Unix(),
		Type:      1,
	}

	aggregator := NewMessageAggregator()
	out := make(chan model.Msg, 1)
	aggregator.handleMessage(context.Background(), msg, out)

	sessionID := state.BuildSessionID(msg.User_id, msg.Group_id, msg.Type)
	if sm.HasPendingOrRunningUserTurn(sessionID) {
		t.Fatalf("expected non-target message not to mark pending user turn")
	}
}

func TestAggregatorCarriesLatestRevisionWithoutRegisteringTwice(t *testing.T) {
	sm := state.GetManager()
	sm.ClearAllSessions()
	t.Cleanup(sm.ClearAllSessions)
	cfg := config.GetConfig()
	previousTarget := cfg.TargetId
	cfg.TargetId = 42
	t.Cleanup(func() { cfg.TargetId = previousTarget })
	a, accepted := RegisterUserMessage(model.Msg{Message: "A", User_id: 42, Type: 1, MessageID: 101})
	if !accepted {
		t.Fatal("A was not accepted")
	}
	ctx, finish := sm.BeginUserReply(context.Background(), state.PrivateSessionID(42), a.UserRevision)
	defer finish()
	aggregator := NewMessageAggregator()
	out := make(chan model.Msg, 2)
	aggregator.handleMessage(context.Background(), a, out)
	if ctx.Err() != nil {
		t.Fatal("aggregator registered A a second time")
	}
	aggregator.handleMessage(context.Background(), model.Msg{Message: "B", User_id: 42, Type: 1, MessageID: 102}, out)
	if ctx.Err() == nil {
		t.Fatal("B did not invalidate A before aggregation finished")
	}
	aggregator.flushBucket(context.Background(), state.PrivateSessionID(42), out)
	batch := <-out
	if batch.Message != "A\nB" || batch.UserRevision != a.UserRevision+1 || len(batch.MessageIDs) != 2 {
		t.Fatalf("unexpected batch: %+v", batch)
	}
	if _, accepted := RegisterUserMessage(model.Msg{Message: "A", User_id: 42, Type: 1, MessageID: 101}); accepted {
		t.Fatal("duplicate was accepted after its aggregation bucket was flushed")
	}
}
