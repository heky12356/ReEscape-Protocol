package state

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestNewUserMessageCancelsGenerationAndPreservesNewPending(t *testing.T) {
	sm := GetManager()
	sm.ClearAllSessions()
	t.Cleanup(sm.ClearAllSessions)
	sessionID := PrivateSessionID(42)
	a, _ := sm.ReceiveUserMessage(sessionID, "A", time.Now())
	sm.BeginUserTurnRevision(sessionID, a, time.Now())
	ctx, finish := sm.BeginUserReply(context.Background(), sessionID, a)
	defer finish()
	b, _ := sm.ReceiveUserMessage(sessionID, "B", time.Now())
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatal("B did not cancel A's generation")
	}
	sm.EndUserTurnRevision(sessionID, a, time.Now())
	if !sm.HasPendingOrRunningUserTurn(sessionID) {
		t.Fatal("ending A cleared B's pending marker")
	}
	sm.BeginUserTurnRevision(sessionID, b, time.Now())
	bCtx, bFinish := sm.BeginUserReply(context.Background(), sessionID, b)
	defer bFinish()
	sm.EndUserTurnRevision(sessionID, a, time.Now())
	finish()
	if bCtx.Err() != nil || !sm.HasPendingOrRunningUserTurn(sessionID) {
		t.Fatal("late A cleanup damaged B")
	}
	sm.EndUserTurnRevision(sessionID, b, time.Now())
	if sm.HasPendingOrRunningUserTurn(sessionID) {
		t.Fatal("B did not clear its own gate")
	}
}

func TestDuplicateUserMessageDoesNotCancelCurrentReply(t *testing.T) {
	sm := GetManager()
	sm.ClearAllSessions()
	t.Cleanup(sm.ClearAllSessions)
	sessionID := PrivateSessionID(42)
	revision, _ := sm.ReceiveUserMessage(sessionID, "message:1", time.Now())
	ctx, finish := sm.BeginUserReply(context.Background(), sessionID, revision)
	defer finish()
	duplicateRevision, accepted := sm.ReceiveUserMessage(sessionID, "message:1", time.Now())
	if accepted || duplicateRevision != revision || ctx.Err() != nil {
		t.Fatal("duplicate invalidated the active reply")
	}
	if _, accepted := sm.ReceiveUserMessage(PrivateSessionID(43), "message:1", time.Now()); !accepted {
		t.Fatal("dedupe leaked across sessions")
	}
}

func TestStaleBatchCannotGenerateOrWriteOrReplaceNewGeneration(t *testing.T) {
	sm := GetManager()
	sm.ClearAllSessions()
	t.Cleanup(sm.ClearAllSessions)
	sessionID := PrivateSessionID(42)
	a, _ := sm.ReceiveUserMessage(sessionID, "A", time.Now())
	b, _ := sm.ReceiveUserMessage(sessionID, "B", time.Now())
	current, finish := sm.BeginUserReply(context.Background(), sessionID, b)
	defer finish()
	stale, staleFinish := sm.BeginUserReply(context.Background(), sessionID, a)
	defer staleFinish()
	if stale.Err() == nil || current.Err() != nil {
		t.Fatal("stale generation took ownership")
	}
	written := false
	err := sm.WriteUserReply(context.Background(), sessionID, a, func() error { written = true; return nil })
	if !errors.Is(err, context.Canceled) || written {
		t.Fatal("stale reply crossed the send boundary")
	}
	if err := sm.WriteUserReply(current, sessionID, b, func() error { written = true; return nil }); err != nil || !written {
		t.Fatalf("current reply failed: %v", err)
	}
}

func TestStaleAndProactiveDeliveriesCannotCancelCurrentUserDelivery(t *testing.T) {
	sm := GetManager()
	sm.ClearAllSessions()
	t.Cleanup(sm.ClearAllSessions)
	sessionID := PrivateSessionID(42)
	a, _ := sm.ReceiveUserMessage(sessionID, "A", time.Now())
	b, _ := sm.ReceiveUserMessage(sessionID, "B", time.Now())
	sm.BeginUserTurnRevision(sessionID, b, time.Now())
	current, cancel, started := sm.BeginReplyDelivery(context.Background(), sessionID, "B", "B", b, false)
	defer cancel()
	defer sm.EndActiveDelivery(sessionID, "B")
	if !started {
		t.Fatal("current user delivery was rejected")
	}
	for _, proactive := range []bool{false, true} {
		stale, cleanup, started := sm.BeginReplyDelivery(context.Background(), sessionID, "old", "old", a, proactive)
		cleanup()
		if started || stale.Err() == nil || current.Err() != nil {
			t.Fatal("obsolete delivery displaced current user delivery")
		}
	}
	proactive, cleanup, started := sm.BeginReplyDelivery(context.Background(), sessionID, "proactive", "proactive", 0, true)
	cleanup()
	if started || proactive.Err() == nil || current.Err() != nil {
		t.Fatal("proactive delivery displaced running user delivery")
	}
}
