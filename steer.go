package a3

import (
	"context"
	"errors"
	"fmt"

	providerclaude "github.com/grafana/a3/internal/providers/claude"
)

// ErrSteerUnsupported reports a provider whose active turn takes no added
// input.
var ErrSteerUnsupported = errors.New("a3: steering unsupported")

// ErrSteerTurnEnded reports a steer after the provider ended its turn, so the
// turn takes no more input even while the process runs on, as Claude Code
// does for its background tasks after its result.
var ErrSteerTurnEnded = errors.New("a3: the provider's turn already ended")

// Steer adds a user message to the active turn, where the provider can take
// one: Codex app-server's turn/steer, a Pi prompt sent to steer, a Claude
// Code user message that Claude Code reports the progress of, the Cursor
// SDK's run.steer, or one more OpenCode ACP prompt, which OpenCode adds to the
// running turn. The provider reads it at its next step.
// It returns ErrSteerUnsupported for other providers, and an error when the
// provider refuses, for example because the turn just ended.
func (r *Conversation) Steer(ctx context.Context, text string) error {
	return r.SteerWithDrop(ctx, text, nil)
}

// SteerWithDrop is Steer with a function that hears a message the provider
// dropped after it took it: Claude Code can drop a queued message, or end
// before it reads it. dropped is called at most once, after SteerWithDrop
// returned nil, and never after Stop. Other providers never call it.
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
	// The provider answers a steer in its output; stop waiting when the
	// process ends first.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-r.done:
			cancel()
		case <-ctx.Done():
		}
	}()
	switch {
	case r.codexRPC != nil:
		if err := r.codexRPC.Steer(ctx, text); err != nil {
			return fmt.Errorf("steer Codex: %w", err)
		}
	case r.piRPC != nil:
		if err := r.piRPC.Steer(ctx, text); err != nil {
			return fmt.Errorf("steer Pi: %w", err)
		}
	case r.claudeRPC != nil:
		if err := r.claudeRPC.Steer(ctx, text, dropped); err != nil {
			if errors.Is(err, providerclaude.ErrTurnSettled) {
				return fmt.Errorf("steer Claude Code: %w: %w", ErrSteerTurnEnded, err)
			}
			return fmt.Errorf("steer Claude Code: %w", err)
		}
	case r.cursorSDK != nil:
		if err := r.cursorSDK.Steer(ctx, text); err != nil {
			return fmt.Errorf("steer Cursor: %w", err)
		}
	case r.acpRPC != nil && (r.req.Provider == Opencode || r.req.Provider == Antigravity):
		if err := r.acpRPC.Steer(ctx, text); err != nil {
			return fmt.Errorf("steer %s: %w", r.req.Provider, err)
		}
	default:
		return ErrSteerUnsupported
	}
	return nil
}

// PromptRunning reports that an ACP agent works on the turn's prompt: its
// session exists, and the prompt reached the agent and has no answer yet. It
// reports false for the other providers, and before the conversation is
// ready.
func (r *Conversation) PromptRunning() bool {
	select {
	case <-r.ready:
	default:
		return false
	}
	return r.acpRPC != nil && r.acpRPC.PromptRunning()
}

// BackgroundOnly reports that the provider ended its reply and runs on only
// for its background work, as Claude Code does for its background tasks
// after its result. Its turn then takes a steered message as a new reply. It
// reports false for the other providers, before the conversation is ready
// and after it finished.
func (r *Conversation) BackgroundOnly() bool {
	select {
	case <-r.ready:
	default:
		return false
	}
	select {
	case <-r.done:
		return false
	default:
	}
	return r.claudeRPC != nil && r.claudeRPC.BackgroundOnly()
}

// OnBackgroundOnly sets the function that hears each time the provider ends
// a reply while it runs on for background work; BackgroundOnly then reports
// true. fn runs on the provider's reader goroutine, so it must not block.
// Providers other than Claude Code never call it.
func (r *Conversation) OnBackgroundOnly(fn func()) {
	r.backgroundOnlyMu.Lock()
	r.onBackgroundOnly = fn
	r.backgroundOnlyMu.Unlock()
}

func (r *Conversation) noteBackgroundOnly() {
	r.backgroundOnlyMu.Lock()
	fn := r.onBackgroundOnly
	r.backgroundOnlyMu.Unlock()
	if fn != nil {
		fn()
	}
}
