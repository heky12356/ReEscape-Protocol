package app

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"project-yume/internal/agent"
	"project-yume/internal/config"
	"project-yume/internal/modelqueue"
	"project-yume/internal/state"
	"project-yume/internal/storage"
	"project-yume/internal/utils"
)

func groupEventAddressed(e storage.GroupEvent, own map[int64]bool) bool {
	if e.Role != "user" {
		return false
	}
	if own[e.ReplyTo] {
		return true
	}
	for _, id := range e.Mentions {
		if e.SelfID != 0 && id == e.SelfID {
			return true
		}
	}
	return false
}

func (g *GroupChatManager) dispatchReplies(ctx context.Context, conn *websocket.Conn, id int64, pending *sync.WaitGroup) error {
	cfg := config.GetConfig()
	if err := g.persistence.QueueObservedGroupReplies(ctx, id, time.Duration(cfg.GroupReplyMergeWindowMs)*time.Millisecond); err != nil {
		return err
	}
	jobs, err := g.persistence.PendingGroupReplies(ctx, id, time.Now())
	if err != nil {
		return err
	}
	for _, job := range jobs {
		key := [2]int64{id, job.UserID}
		if !g.tryStartGroupReply(id, job.UserID) {
			continue
		}
		claimed, err := g.persistence.ClaimGroupReply(ctx, &job)
		if err != nil || !claimed {
			g.mu.Lock()
			delete(g.memberBusy, key)
			g.replyActive[id]--
			g.mu.Unlock()
			if err != nil {
				return err
			}
			continue
		}
		pending.Add(1)
		go func(job storage.GroupReplyJob) {
			defer pending.Done()
			defer func() { g.mu.Lock(); delete(g.memberBusy, key); g.replyActive[id]--; g.mu.Unlock() }()
			attempted, err := g.runQueuedReply(ctx, conn, job)
			if finishErr := g.persistence.FinishGroupReply(context.WithoutCancel(ctx), job, attempted, err); finishErr != nil {
				utils.Error("finish group reply %d: %v", job.ID, finishErr)
			}
			if err != nil && ctx.Err() == nil {
				utils.Warn("group %d member %d reply job %d: %v", id, job.UserID, job.ID, err)
			}
		}(job)
	}
	return nil
}

func (g *GroupChatManager) tryStartGroupReply(id, uid int64) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	key := [2]int64{id, uid}
	limit := config.GetConfig().GroupReplyConcurrency
	if g.memberBusy[key] || (limit > 0 && g.replyActive[id] >= limit) {
		return false
	}
	g.memberBusy[key] = true
	g.replyActive[id]++
	return true
}

func (g *GroupChatManager) runQueuedReply(ctx context.Context, conn *websocket.Conn, job storage.GroupReplyJob) (bool, error) {
	events, history, err := g.snapshot(ctx, job.GroupID)
	if err != nil {
		return false, err
	}
	attempted, err := g.reply(ctx, conn, job.GroupID, job.Target, events, history, true, participationOutcome{Participate: true, Action: "answer", MaxSegments: 3, ReplyTo: true}, &job)
	if attempted {
		err = errors.Join(err, g.persistence.RecordGroupReplyTime(context.WithoutCancel(ctx), job.GroupID, time.Now()))
	}
	return attempted, err
}

func (g *GroupChatManager) lockGroupDelivery(ctx context.Context, id int64) (func(), error) {
	g.mu.Lock()
	if g.deliveryLocks == nil {
		g.deliveryLocks = map[int64]chan struct{}{}
	}
	lock := g.deliveryLocks[id]
	if lock == nil {
		lock = make(chan struct{}, 1)
		g.deliveryLocks[id] = lock
	}
	g.mu.Unlock()
	select {
	case lock <- struct{}{}:
		return func() { <-lock }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (g *GroupChatManager) scheduleCompaction(ctx context.Context, id int64, pending *sync.WaitGroup) {
	runtime := g.runtime.Get()
	if runtime == nil {
		return
	}
	g.mu.Lock()
	if g.compactBusy[id] || time.Since(g.compactAttempts[id]) < 30*time.Second {
		g.mu.Unlock()
		return
	}
	g.compactBusy[id] = true
	g.compactAttempts[id] = time.Now()
	g.mu.Unlock()
	pending.Add(1)
	go func() {
		defer pending.Done()
		defer func() { g.mu.Lock(); g.compactBusy[id] = false; g.compactAttempts[id] = time.Now(); g.mu.Unlock() }()
		events, _, err := g.snapshot(ctx, id)
		if err != nil || len(events) == 0 {
			return
		}
		last := events[len(events)-1]
		history, checkpoint := state.GetManager().WorkingHistory(state.GroupSessionID(id))
		turn := agent.NewTurnContext(agent.TurnInput{SessionID: state.GroupSessionID(id), TurnID: utils.NewRequestID("group-context"), UserID: last.UserID, GroupID: id, Message: groupEventText(last), Parts: last.Parts, HistorySnapshot: history, WorkingContextSnapshot: &checkpoint})
		compactCtx, cancel := context.WithTimeout(modelqueue.Background(ctx), time.Duration(config.GetConfig().ReactTotalTimeoutMs)*time.Millisecond)
		defer cancel()
		if err = runtime.CompactObservedContext(compactCtx, turn); err != nil {
			if ctx.Err() == nil {
				utils.Warn("group %d background compaction: %v", id, err)
			}
		} else if err = state.GetManager().Flush(); err != nil {
			utils.Warn("group %d compaction flush: %v", id, err)
		}
	}()
}
