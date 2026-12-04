package agent

import (
	"context"
	"sync"
	"time"

	openai "github.com/sashabaranov/go-openai"
	"project-yume/internal/config"
	"project-yume/internal/llm"
	"project-yume/internal/modelqueue"
	"project-yume/internal/service"
	"project-yume/internal/state"
	"project-yume/internal/utils"
)

// runtimeBackgroundTasks admits work before shutdown and waits for all accepted
// work. The runtime owns a separate cancellation scope so foreground request
// deadlines and model-priority metadata cannot silently turn maintenance into
// foreground work.
type runtimeBackgroundTasks struct {
	ctx    context.Context
	cancel context.CancelFunc

	mu      sync.Mutex
	closing bool
	wg      sync.WaitGroup
}

func newRuntimeBackgroundTasks() *runtimeBackgroundTasks {
	ctx, cancel := context.WithCancel(context.Background())
	return &runtimeBackgroundTasks{ctx: ctx, cancel: cancel}
}

func (t *runtimeBackgroundTasks) Go(run func(context.Context)) bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closing {
		return false
	}
	t.wg.Add(1)
	go func() {
		defer t.wg.Done()
		run(modelqueue.Background(t.ctx))
	}()
	return true
}

func (t *runtimeBackgroundTasks) Wait() {
	if t != nil {
		t.wg.Wait()
	}
}

func (t *runtimeBackgroundTasks) Close() {
	if t == nil {
		return
	}
	t.mu.Lock()
	if !t.closing {
		t.closing = true
		t.cancel()
	}
	t.mu.Unlock()
	t.wg.Wait()
}

func (r *Runtime) scheduleStyleObservation(turn *TurnContext, history []openai.ChatCompletionMessage) bool {
	if r == nil || r.background == nil || turn == nil {
		return false
	}
	userID := turn.UserID()
	sessionID := turn.SessionID()
	turnID := turn.TurnID()
	message := turn.Message()
	history = append([]openai.ChatCompletionMessage(nil), history...)
	settings := service.SnapshotStyleAnalysisSettings()
	if !settings.Enabled {
		return false
	}
	return r.background.Go(func(ctx context.Context) {
		ctx = llm.WithRequestScope(ctx, sessionID, turnID)
		if err := service.AnalyzeInteractionStyleWithSettings(
			ctx, r.orchestrator, userID, sessionID, turnID, message, history, settings,
		); err != nil {
			utils.Warn("background style observation skipped: %v", err)
		}
	})
}

// ScheduleContextCompaction starts a background summary pass for a frozen turn
// snapshot. Group replies use their existing scheduler; private turns call this
// after admitting the user message so the reply never waits for a memory model.
func (r *Runtime) ScheduleContextCompaction(turn *TurnContext) bool {
	if r == nil || r.background == nil || turn == nil ||
		turn.frozenCheckpoint == nil || turn.compacting {
		return false
	}
	sessionID := turn.SessionID()
	observed := cloneTurnForBackground(turn)
	r.compactMu.Lock()
	if r.compactions == nil {
		r.compactions = make(map[string]bool)
	}
	if r.compactions[sessionID] {
		r.compactMu.Unlock()
		return false
	}
	r.compactions[sessionID] = true
	r.compactMu.Unlock()

	timeout := time.Duration(config.GetConfig().ReactTotalTimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	accepted := r.background.Go(func(parent context.Context) {
		defer func() {
			r.compactMu.Lock()
			delete(r.compactions, sessionID)
			r.compactMu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(parent, timeout)
		defer cancel()
		if err := r.CompactObservedContext(ctx, observed); err != nil {
			if parent.Err() == nil {
				utils.Warn("private background compaction skipped for %s: %v", sessionID, err)
			}
			return
		}
		if err := state.GetManager().Flush(); err != nil {
			utils.Warn("private compaction flush failed for %s: %v", sessionID, err)
		}
	})
	if !accepted {
		r.compactMu.Lock()
		delete(r.compactions, sessionID)
		r.compactMu.Unlock()
	}
	return accepted
}

// cloneTurnForBackground copies every mutable field that a maintenance pass may
// inspect. The clone is created before the worker is admitted, so it never
// shares TurnContext fields with the foreground ReAct state machine.
func cloneTurnForBackground(turn *TurnContext) *TurnContext {
	if turn == nil {
		return nil
	}
	return NewTurnContext(TurnInput{
		RequestID:                  turn.RequestID(),
		TurnID:                     turn.TurnID(),
		SessionID:                  turn.SessionID(),
		UserID:                     turn.UserID(),
		GroupID:                    turn.GroupID(),
		ChatType:                   turn.ChatType(),
		Message:                    turn.Message(),
		Parts:                      turn.Parts(),
		ReferenceTime:              turn.ReferenceTime(),
		StartedAt:                  turn.StartedAt(),
		EndedAt:                    turn.EndedAt(),
		Aggregated:                 turn.Aggregated(),
		SegmentCount:               turn.SegmentCount(),
		RawSegments:                turn.RawSegments(),
		RawSegmentTimes:            turn.RawSegmentTimes(),
		PreviousUserMessageAt:      turn.PreviousUserMessageAt(),
		PreviousAssistantMessageAt: turn.PreviousAssistantMessageAt(),
		PreviousInteractionAt:      turn.PreviousInteractionAt(),
		ReplyGuidance:              turn.ReplyGuidance(),
		Trigger:                    Trigger(turn.Trigger()),
		Actor:                      Actor(turn.Actor()),
		HistorySnapshot:            turn.frozenHistory,
		WorkingContextSnapshot:     turn.frozenCheckpoint,
	})
}

func (r *Runtime) WaitBackground() {
	if r != nil && r.background != nil {
		r.background.Wait()
	}
}

// Close rejects new maintenance work, cancels accepted work, and waits for it
// before callers tear down model clients or persistence.
func (r *Runtime) Close() {
	if r != nil && r.background != nil {
		r.background.Close()
	}
}
