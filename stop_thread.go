package a3

import (
	"context"
	"errors"
	"fmt"

	"github.com/grafana/a3/internal/providers"
)

// ErrStopThreadUnsupported reports a provider that cannot stop one child
// thread apart from the turn.
var ErrStopThreadUnsupported = errors.New("a3: stopping a subagent is unsupported")

// ErrThreadNotRunning reports a child thread that the provider does not know
// as running, such as one that already ended.
var ErrThreadNotRunning = providers.ErrThreadNotRunning

// StopThread stops one child thread of the active turn, such as a subagent,
// and leaves the turn running: Claude Code's stop_task, or Codex
// app-server's turn/interrupt on the child's thread. It returns
// ErrStopThreadUnsupported for other providers and ErrThreadNotRunning for a
// thread that is not running.
func (r *Conversation) StopThread(ctx context.Context, id ThreadID) error {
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
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(r.runCtx, cancel)
	defer stop()
	var err error
	switch {
	case r.claudeRPC != nil:
		err = r.claudeRPC.StopThread(ctx, string(id))
	case r.codexRPC != nil:
		err = r.codexRPC.StopThread(ctx, string(id))
	default:
		return ErrStopThreadUnsupported
	}
	if err != nil && !errors.Is(err, ErrThreadNotRunning) {
		return fmt.Errorf("stop subagent: %w", err)
	}
	return err
}
