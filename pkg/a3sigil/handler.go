//go:build a3sigil

package a3sigil

import (
	"context"
	"fmt"

	"github.com/grafana/a3/pkg/a3"
	"github.com/grafana/sigil/sdks/go/sigil"
)

type Options struct {
	AgentName    string
	AgentVersion string
}

type Handler struct {
	client generationClient
	opts   Options
}

type generationClient interface {
	StartGeneration(context.Context, sigil.GenerationStart) (context.Context, generationRecorder)
}

type shutdownClient interface {
	Shutdown(context.Context) error
}

type generationRecorder interface {
	SetCallError(error)
	SetResult(sigil.Generation, error)
	End()
}

type sigilClient struct {
	client *sigil.Client
}

type runContextKey struct{}

type runState struct {
	recorder generationRecorder
	start    sigil.GenerationStart
}

var _ a3.RunHandler = (*Handler)(nil)

func New(client *sigil.Client, opts Options) *Handler {
	return newHandler(sigilClient{client: client}, opts)
}

func newHandler(client generationClient, opts Options) *Handler {
	return &Handler{
		client: client,
		opts:   opts,
	}
}

func (c sigilClient) StartGeneration(ctx context.Context, start sigil.GenerationStart) (context.Context, generationRecorder) {
	if c.client == nil {
		return ctx, nil
	}
	callCtx, recorder := c.client.StartGeneration(ctx, start)
	return callCtx, recorder
}

func (c sigilClient) Shutdown(ctx context.Context) error {
	if c.client == nil {
		return nil
	}
	return c.client.Shutdown(ctx)
}

func (h *Handler) RunStarted(ctx context.Context, info a3.RunInfo) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if h == nil || h.client == nil {
		return ctx
	}

	start := sigil.GenerationStart{
		ID:             info.ID,
		ConversationID: string(info.Conversation),
		AgentName:      h.opts.AgentName,
		AgentVersion:   h.opts.AgentVersion,
		Mode:           sigil.GenerationModeSync,
		Model: sigil.ModelRef{
			Provider: string(info.Provider),
		},
		Metadata:  startMetadata(info),
		StartedAt: info.StartedAt,
	}
	callCtx, recorder := h.client.StartGeneration(ctx, start)
	if callCtx == nil {
		callCtx = ctx
	}
	if recorder == nil {
		return callCtx
	}
	return context.WithValue(callCtx, runContextKey{}, runState{
		recorder: recorder,
		start:    start,
	})
}

func (h *Handler) RunEvent(context.Context, a3.RunEvent) {
}

func (h *Handler) RunFinished(ctx context.Context, result a3.RunResult) {
	if h == nil || ctx == nil {
		return
	}
	state, ok := ctx.Value(runContextKey{}).(runState)
	if !ok || state.recorder == nil {
		return
	}

	generation := h.generation(state.start, result)
	if result.ExitCode != 0 {
		state.recorder.SetCallError(fmt.Errorf("a3 run %s exited with exit code %d", generation.ID, result.ExitCode))
	}
	state.recorder.SetResult(generation, nil)
	state.recorder.End()
}

// Shutdown flushes a Sigil client that supports shutdown.
func (h *Handler) Shutdown(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if h == nil || h.client == nil {
		return nil
	}

	client, ok := h.client.(shutdownClient)
	if !ok {
		return nil
	}
	return client.Shutdown(ctx)
}

func (h *Handler) generation(start sigil.GenerationStart, result a3.RunResult) sigil.Generation {
	runID := result.RunID
	if runID == "" {
		runID = start.ID
	}
	provider := string(result.Provider)
	if provider == "" {
		provider = start.Model.Provider
	}
	conversationID := string(result.Conversation)
	if conversationID == "" {
		conversationID = start.ConversationID
	}
	startedAt := result.StartedAt
	if startedAt.IsZero() {
		startedAt = start.StartedAt
	}

	metadata := cloneMetadata(start.Metadata)
	if runID != "" {
		metadata["run_id"] = runID
	}
	metadata["exit_code"] = result.ExitCode
	if len(result.OutputLogPaths) > 0 {
		metadata["output_log_paths"] = cloneStringMap(result.OutputLogPaths)
	}

	generation := sigil.Generation{
		ID:             runID,
		ConversationID: conversationID,
		AgentName:      start.AgentName,
		AgentVersion:   start.AgentVersion,
		Mode:           sigil.GenerationModeSync,
		Model: sigil.ModelRef{
			Provider: provider,
		},
		StartedAt:   startedAt,
		CompletedAt: result.FinishedAt,
		Metadata:    metadata,
	}
	if result.Output != "" {
		generation.Output = []sigil.Message{sigil.AssistantTextMessage(result.Output)}
	}
	return generation
}

func startMetadata(info a3.RunInfo) map[string]any {
	metadata := make(map[string]any, 4)
	if info.ID != "" {
		metadata["run_id"] = info.ID
	}
	if info.Name != "" {
		metadata["task_name"] = info.Name
	}
	if info.Workdir != "" {
		metadata["workdir"] = info.Workdir
	}
	if info.OutputLogDir != "" {
		metadata["output_log_dir"] = info.OutputLogDir
	}
	return metadata
}

func cloneMetadata(in map[string]any) map[string]any {
	out := make(map[string]any, len(in)+2)
	for key, value := range in {
		out[key] = value
	}
	return out
}

func cloneStringMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}
