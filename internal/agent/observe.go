package agent

import (
	"context"

	"project-yume/internal/llm"
)

func (r *Runtime) CompactObservedContext(ctx context.Context, turn *TurnContext) error {
	ctx = llm.WithRequestScope(ctx, turn.SessionID(), turn.TurnID())
	_, err := r.prepareMessages(ctx, turn, nil)
	return err
}
