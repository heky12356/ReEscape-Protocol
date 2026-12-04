package app

import (
	"errors"
	"sync"

	"project-yume/internal/assets"
	"project-yume/internal/llm"
	"project-yume/internal/utils"
)

// workerGroup closes admission before waiting. A plain WaitGroup would allow
// a reconnect or shutdown race to add a producer after Wait observed zero.
type workerGroup struct {
	mu      sync.Mutex
	wg      sync.WaitGroup
	closing bool
}

func (g *workerGroup) Go(run func()) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closing {
		return false
	}
	g.wg.Add(1)
	go func() {
		defer g.wg.Done()
		run()
	}()
	return true
}

func (g *workerGroup) Wait() {
	g.mu.Lock()
	g.closing = true
	g.mu.Unlock()
	g.wg.Wait()
}

func (c *Components) StartConnectionSupervisor() {
	c.workers.Go(func() { RunConnectionSupervisor(c.ctx, c) })
}

// Stop keeps storage alive while producers finish cancellation and delivery
// bookkeeping. Only then can the final snapshots and write queue be drained.
func (c *Components) Stop() error {
	if c == nil {
		return nil
	}
	c.stopOnce.Do(func() {
		if c.cancel != nil {
			c.cancel()
		}
		c.workers.Wait()
		if c.AgentRuntime != nil {
			c.AgentRuntime.Close()
		}
		if c.EventHooks != nil {
			c.EventHooks.Close()
		}
		if c.FlushWorker != nil {
			c.stopErr = c.FlushWorker.Stop()
		}
		llm.SetAuditPersistence(nil)
		assets.SetPersistence(nil)
		// A provider that ignores cancellation may return late. Disable raw
		// logging before removing the database sink to prevent file fallback.
		c.stopErr = errors.Join(c.stopErr, utils.ConfigureAIRawLogger(false, ""))
		utils.SetRuntimeLogSink(nil)
		if c.Persistence != nil {
			c.stopErr = errors.Join(c.stopErr, c.Persistence.Close())
		}
	})
	return c.stopErr
}
