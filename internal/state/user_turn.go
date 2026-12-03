package state

import (
	"context"
	"sync"
	"time"
)

// The per-session lock orders incoming messages against the final websocket
// write. No StateManager lock is held during network I/O or model generation.
type userTurnControl struct {
	mu         sync.Mutex
	revision   uint64
	pending    uint64
	running    uint64
	generation uint64
	cancel     context.CancelFunc
	seen       map[string]time.Time
}

func (sm *StateManager) userTurnControl(sessionID string) *userTurnControl {
	value, _ := sm.userTurnControls.LoadOrStore(sessionID, &userTurnControl{})
	return value.(*userTurnControl)
}

// ReceiveUserMessage invalidates generation and unsent delivery immediately,
// before aggregation. Duplicates must not cancel a valid reply a second time.
func (sm *StateManager) ReceiveUserMessage(sessionID, key string, at time.Time) (uint64, bool) {
	control := sm.userTurnControl(sessionID)
	control.mu.Lock()
	now := time.Now()
	if control.seen == nil {
		control.seen = make(map[string]time.Time)
	}
	for existing, seenAt := range control.seen {
		if now.Sub(seenAt) >= 5*time.Minute {
			delete(control.seen, existing)
		}
	}
	if key != "" {
		if _, duplicate := control.seen[key]; duplicate {
			revision := control.revision
			control.mu.Unlock()
			return revision, false
		}
		control.seen[key] = now
	}
	control.revision++
	revision := control.revision
	control.pending = revision
	if control.cancel != nil {
		control.cancel()
	}
	sm.CancelActiveDelivery(sessionID)
	if at.IsZero() {
		at = now
	}
	sm.mu.Lock()
	session := sm.ensureSessionLocked(sessionID, 0, 0, 0)
	session.PendingUserTurnAt = at
	session.LastUpdated = at
	sm.mu.Unlock()
	control.mu.Unlock()
	sm.markDirty()
	return revision, true
}

func (sm *StateManager) BeginUserTurnRevision(sessionID string, revision uint64, at time.Time) uint64 {
	if at.IsZero() {
		at = time.Now()
	}
	control := sm.userTurnControl(sessionID)
	control.mu.Lock()
	if revision == 0 {
		if control.revision == 0 {
			control.revision++
		}
		revision = control.revision
	}
	control.running = revision
	sm.mu.Lock()
	session := sm.ensureSessionLocked(sessionID, 0, 0, 0)
	if control.pending <= revision {
		control.pending = 0
		session.PendingUserTurnAt = time.Time{}
	}
	session.UserTurnInFlight = true
	session.LastUpdated = at
	sm.mu.Unlock()
	control.mu.Unlock()
	sm.markDirty()
	return revision
}

func (sm *StateManager) EndUserTurnRevision(sessionID string, revision uint64, at time.Time) {
	if at.IsZero() {
		at = time.Now()
	}
	control := sm.userTurnControl(sessionID)
	control.mu.Lock()
	if revision == 0 {
		revision = control.running
		if revision == 0 {
			revision = control.revision
		}
	}
	sm.mu.Lock()
	session := sm.ensureSessionLocked(sessionID, 0, 0, 0)
	if control.running == revision {
		control.running = 0
		session.UserTurnInFlight = false
	}
	if control.pending <= revision {
		control.pending = 0
		session.PendingUserTurnAt = time.Time{}
	}
	session.LastUpdated = at
	sm.mu.Unlock()
	control.mu.Unlock()
	sm.markDirty()
}

// BeginUserReply covers generation, pacing and outbound queueing with one
// cancellation scope. A stale queued batch cannot take over a newer reply.
func (sm *StateManager) BeginUserReply(parent context.Context, sessionID string, revision uint64) (context.Context, func()) {
	control := sm.userTurnControl(sessionID)
	control.mu.Lock()
	defer control.mu.Unlock()
	ctx, cancel := context.WithCancel(parent)
	if revision != 0 && revision != control.revision {
		cancel()
		return ctx, func() {}
	}
	if control.cancel != nil {
		control.cancel()
	}
	control.generation++
	generation := control.generation
	control.cancel = cancel
	return ctx, func() {
		control.mu.Lock()
		if control.generation == generation {
			control.cancel = nil
		}
		cancel()
		control.mu.Unlock()
	}
}

// BeginReplyDelivery prevents an obsolete or proactive reply from cancelling
// the newer user delivery while trying to acquire delivery ownership.
func (sm *StateManager) BeginReplyDelivery(parent context.Context, sessionID, deliveryID, turnID string, revision uint64, proactive bool) (context.Context, context.CancelFunc, bool) {
	control := sm.userTurnControl(sessionID)
	control.mu.Lock()
	defer control.mu.Unlock()
	if parent.Err() != nil || (revision != 0 && revision != control.revision) || (proactive && sm.HasPendingOrRunningUserTurn(sessionID)) {
		ctx, cancel := context.WithCancel(parent)
		cancel()
		return ctx, cancel, false
	}
	ctx, cancel, _ := sm.BeginActiveDelivery(parent, sessionID, deliveryID, turnID)
	return ctx, cancel, true
}

// WriteUserReply is the final commit gate. Once write succeeds, that segment
// belongs in history even if a new message arrives before the OneBot receipt.
func (sm *StateManager) WriteUserReply(ctx context.Context, sessionID string, revision uint64, write func() error) error {
	control := sm.userTurnControl(sessionID)
	control.mu.Lock()
	defer control.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if revision != 0 && revision != control.revision {
		return context.Canceled
	}
	return write()
}

func (sm *StateManager) resetUserTurnControl(sessionID string) {
	control := sm.userTurnControl(sessionID)
	control.mu.Lock()
	defer control.mu.Unlock()
	if control.cancel != nil {
		control.cancel()
	}
	control.cancel = nil
	control.revision++
	control.pending, control.running = 0, 0
	control.seen = nil
	sm.CancelActiveDelivery(sessionID)
}
