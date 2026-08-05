// Package agento11y records A3 conversation lifecycle telemetry with Grafana
// Agent Observability.
package agento11y

import (
	"context"
	"time"

	"github.com/grafana/a3"
	sdk "github.com/grafana/agento11y/go/agento11y"
)

// Config configures an Agent Observability lifecycle hook.
type Config struct {
	// Client records Agent Observability generations. When nil, New creates a
	// client from the Agent Observability environment configuration.
	//
	// Supplying a client lets the application share its Agent Observability
	// configuration and control when buffered telemetry is shut down.
	Client *sdk.Client
	// Tags are default telemetry labels. Request.Tags are merged over these
	// labels for each conversation.
	Tags map[string]string
}

type recorderContextKey struct{}

type hook struct {
	client *sdk.Client
	tags   map[string]string
}

// New returns an A3 Hook that records one Agent Observability generation for
// each A3 conversation. It records provider, selected model, timing, outcome,
// and configured tags. It does not record prompts, raw process output, stderr,
// or provider event data.
//
// Register the returned hook with a3.WithHook. Request.Tags override matching
// Config.Tags for that conversation.
func New(config Config) a3.Hook {
	client := config.Client
	if client == nil {
		client = sdk.NewClient(sdk.Config{})
	}
	return (&hook{client: client, tags: cloneTags(config.Tags)}).handle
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
	if h.client == nil {
		return ctx
	}
	// Agent Observability context tags are dimensions: unlike GenerationStart
	// tags, they are emitted on both spans and metrics as well as exported with
	// the generation record.
	ctx = sdk.WithTags(ctx, mergeTags(h.tags, info.Tags))
	ctx, recorder := h.client.StartStreamingGeneration(ctx, sdk.GenerationStart{
		ConversationID: info.ID,
		AgentName:      string(info.Provider),
		OperationName:  "a3.conversation",
		Model: sdk.ModelRef{
			Provider: string(info.Provider),
			Name:     info.ModelName,
		},
		// A3 does not have the provider's model input or output. Keep this
		// operation metadata-only even if the supplied SDK client captures
		// generation content elsewhere.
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

func mergeTags(defaults, request map[string]string) map[string]string {
	if len(defaults) == 0 && len(request) == 0 {
		return nil
	}
	tags := cloneTags(defaults)
	if tags == nil {
		tags = make(map[string]string, len(request))
	}
	for key, value := range request {
		tags[key] = value
	}
	return tags
}

func cloneTags(tags map[string]string) map[string]string {
	if len(tags) == 0 {
		return nil
	}
	clone := make(map[string]string, len(tags))
	for key, value := range tags {
		clone[key] = value
	}
	return clone
}
