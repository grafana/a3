// Package agento11y records A3 conversation lifecycle telemetry with Grafana
// Agent Observability.
package agento11y

import (
	"context"
	"errors"
	"time"

	"github.com/grafana/a3"
	sdk "github.com/grafana/agento11y/go/agento11y"
)

// ErrNilClient reports that New was called without an Agent Observability
// client.
var ErrNilClient = errors.New("agento11y: nil client")

type recorderContextKey struct{}

type hook struct {
	client *sdk.Client
}

// New returns an A3 Hook that records one Agent Observability generation for
// each A3 conversation. It records provider, selected model, timing, outcome,
// and configured tags. It does not record prompts, raw process output, stderr,
// or provider event data.
//
// Register the returned hook with a3.WithHook. The caller owns client and must
// shut it down after all A3 conversations finish so buffered telemetry is
// flushed. Configure process-level tags on the SDK client; Request.Tags are
// applied per conversation and override matching client tags.
func New(client *sdk.Client) (a3.Hook, error) {
	if client == nil {
		return nil, ErrNilClient
	}
	return (&hook{client: client}).handle, nil
}

func (h *hook) handle(ctx context.Context, event a3.LifecycleEvent) context.Context {
	switch event.Kind {
	case a3.LifecycleStarted:
		return h.started(ctx, event.Started)
	case a3.LifecycleFinished:
		h.finished(ctx, event.Finished)
	}
	return ctx
}

func (h *hook) started(ctx context.Context, info a3.ConversationInfo) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx = sdk.WithTags(ctx, info.Tags)
	ctx, recorder := h.client.StartStreamingGeneration(ctx, sdk.GenerationStart{
		ConversationID: info.ID,
		OperationName:  "a3.conversation",
		Model: sdk.ModelRef{
			Provider: string(info.Provider),
			Name:     info.ModelName,
		},
		ContentCapture: sdk.ContentCaptureModeMetadataOnly,
		StartedAt:      info.StartedAt,
	})
	return context.WithValue(ctx, recorderContextKey{}, recorder)
}

func (h *hook) finished(ctx context.Context, result a3.Result) {
	recorder, _ := ctx.Value(recorderContextKey{}).(*sdk.GenerationRecorder)
	if recorder == nil {
		return
	}
	completedAt := result.FinishedAt
	if completedAt.IsZero() {
		completedAt = time.Now()
	}
	recorder.SetResult(sdk.Generation{
		ConversationID: result.ID,
		CompletedAt:    completedAt,
		StopReason:     stopReason(result),
	}, nil)
	recorder.End()
}

func stopReason(result a3.Result) string {
	if result.ExitCode == 0 {
		return "completed"
	}
	return "failed"
}
