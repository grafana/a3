package a3

import (
	"context"
	"errors"

	"github.com/grafana/a3/internal/providers/claude"
)

// ErrSteerUnsupported reports that the provider cannot accept input during a turn.
var ErrSteerUnsupported = errors.New("a3: steering unsupported")

// Steer asks Claude Code, Codex, Pi, or OpenCode to read text during the running turn.
// Cancellation stops waiting for acknowledgement. The provider may already
// have received the message. OpenCode acknowledges when its prompt completes.
func (r *Conversation) Steer(ctx context.Context, text string) error {
	return r.SteerWithDrop(ctx, text, nil)
}

// SteerWithDrop also reports when Claude Code drops an acknowledged message
// before reading it. The callback may run concurrently and must not block.
func (r *Conversation) SteerWithDrop(ctx context.Context, text string, dropped func()) error {
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-r.ready:
	case <-r.done:
		return errors.New("a3: conversation finished")
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(r.runCtx, cancel)
	defer stop()
	switch {
	case r.claudeRPC != nil:
		err := r.claudeRPC.Steer(ctx, text, dropped)
		if errors.Is(err, claude.ErrSteerUnsupported) {
			return ErrSteerUnsupported
		}
		return err
	case r.acpRPC != nil && r.req.Provider == Opencode:
		return r.acpRPC.Steer(ctx, text)
	case r.piRPC != nil:
		return r.piRPC.Steer(ctx, text)
	case r.codexRPC != nil:
		return r.codexRPC.Steer(ctx, text)
	default:
		return ErrSteerUnsupported
	}
}
