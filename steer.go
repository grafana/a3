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

// SupportedValue is a boolean observation from a supported conversation transport.
// Supported reports capability, independently of readiness or current activity.
// When Supported is false, Value is false. When Supported is true, Value reports
// whether the condition has been observed; false does not establish inactivity
// while startup is incomplete or provider state is unknown. This two-field type
// cannot distinguish an unknown observation from an observed false condition.
type SupportedValue struct {
	Value     bool
	Supported bool
}

// PromptRunning reports whether the native ACP transport observes an unanswered
// prompt in an existing session. Supported is true for native ACP conversations
// (Gemini, Cursor, Qwen, OpenCode and Antigravity), including before readiness and
// after completion. Exact commands and other providers return the zero value.
// Value is false before readiness, without a runtime, and after completion; during
// startup or protocol failure this is not proof that the agent is idle.
func (r *Conversation) PromptRunning() SupportedValue {
	value := SupportedValue{Supported: r.native && usesACP(r.req.Provider)}
	if !value.Supported {
		return value
	}
	select {
	case <-r.done:
		return value
	default:
	}
	select {
	case <-r.ready:
		value.Value = r.acpRPC != nil && r.acpRPC.PromptRunning()
	default:
	}
	return value
}

// BackgroundOnly reports whether the provider ended its reply and waits only
// for background work. Supported is true for native Claude Code and Antigravity
// conversations, including before readiness and after completion. Antigravity
// holds for detached work when FollowSubagents is enabled. Exact commands and other providers
// return the zero value. Value is false before readiness, without a runtime, and
// after completion; during startup or protocol failure this is not proof that
// there is no background work.
func (r *Conversation) BackgroundOnly() SupportedValue {
	value := SupportedValue{Supported: r.native && (r.req.Provider == Claude || r.req.Provider == Antigravity)}
	if !value.Supported {
		return value
	}
	select {
	case <-r.done:
		return value
	default:
	}
	select {
	case <-r.ready:
		value.Value = (r.claudeRPC != nil && r.claudeRPC.BackgroundOnly()) ||
			(r.acpRPC != nil && r.acpRPC.BackgroundOnly())
	default:
	}
	return value
}

// OnBackgroundOnly sets the function that hears each time the provider ends
// a reply while it runs on for background work; BackgroundOnly then reports
// Value true with Supported true. fn runs on the provider's reader or hold
// goroutine, so it must not block.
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
