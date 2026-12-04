package agent

import (
	"context"

	"project-yume/internal/llm"
)

func (r *Runtime) CompactObservedContext(ctx context.Context, turn *TurnContext) error {
	ctx = llm.WithRequestScope(ctx, turn.SessionID(), turn.TurnID())
	observed := *turn
	observed.compacting = true
	_, err := r.prepareMessages(ctx, &observed, nil)
	return err
}
