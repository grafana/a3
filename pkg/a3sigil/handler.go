//go:build a3sigil

package a3sigil

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/grafana/a3/pkg/a3"
	"github.com/grafana/a3/pkg/a3claude"
	"github.com/grafana/sigil/sdks/go/sigil"
)

type Options struct {
	AgentName          string
	AgentVersion       string
	CapturePromptInput bool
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
	mu           sync.Mutex
	recorder     generationRecorder
	start        sigil.GenerationStart
	input        []sigil.Message
	claudeBlocks []a3claude.Block
}

const stderrSummaryLimit = 512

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
	return context.WithValue(callCtx, runContextKey{}, &runState{
		recorder: recorder,
		start:    start,
		input:    inputMessages(info, h.opts),
	})
}

func (h *Handler) RunEvent(ctx context.Context, event a3.RunEvent) {
	if h == nil || ctx == nil {
		return
	}
	state, ok := ctx.Value(runContextKey{}).(*runState)
	if !ok || state == nil {
		return
	}
	if state.start.Model.Provider != string(a3.ProviderClaude) || event.Type != a3.EventStdout {
		return
	}

	line := a3claude.ParseLine(event.Data)
	if line.Action != a3claude.Assistant || len(line.Blocks) == 0 {
		return
	}
	state.addClaudeBlocks(line.Blocks)
}

func (h *Handler) RunFinished(ctx context.Context, result a3.RunResult) {
	if h == nil || ctx == nil {
		return
	}
	state, ok := ctx.Value(runContextKey{}).(*runState)
	if !ok || state == nil || state.recorder == nil {
		return
	}

	generation := h.generation(state.start, result, state.input, state.claudeBlocksSnapshot())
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

func (h *Handler) generation(start sigil.GenerationStart, result a3.RunResult, input []sigil.Message, blocks []a3claude.Block) sigil.Generation {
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
	if result.Duration > 0 {
		metadata["duration_ms"] = result.Duration.Milliseconds()
	}
	if summary, truncated := stderrSummary(result.Stderr); summary != "" {
		metadata["stderr_summary"] = summary
		metadata["stderr_truncated"] = truncated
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
		Input:       input,
		Metadata:    metadata,
	}
	if output := claudeAssistantOutput(blocks); len(output) > 0 {
		generation.Output = output
	} else if result.Output != "" {
		generation.Output = []sigil.Message{sigil.AssistantTextMessage(result.Output)}
	}
	return generation
}

func (s *runState) addClaudeBlocks(blocks []a3claude.Block) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.claudeBlocks = append(s.claudeBlocks, blocks...)
}

func (s *runState) claudeBlocksSnapshot() []a3claude.Block {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]a3claude.Block(nil), s.claudeBlocks...)
}

func claudeAssistantOutput(blocks []a3claude.Block) []sigil.Message {
	parts := make([]sigil.Part, 0, len(blocks))
	for _, block := range blocks {
		switch block.Type {
		case a3claude.TextBlock:
			if block.Text == "" {
				continue
			}
			parts = append(parts, sigil.TextPart(block.Text))
		case a3claude.ThinkingBlock:
			if block.Thinking == "" {
				continue
			}
			parts = append(parts, sigil.ThinkingPart(block.Thinking))
		case a3claude.ToolUseBlock:
			if strings.TrimSpace(block.Name) == "" {
				continue
			}
			call := sigil.ToolCall{
				ID:   block.ID,
				Name: block.Name,
			}
			if block.Input != "" && json.Valid([]byte(block.Input)) {
				call.InputJSON = json.RawMessage(block.Input)
			}
			parts = append(parts, sigil.ToolCallPart(call))
		}
	}
	if len(parts) == 0 {
		return nil
	}
	return []sigil.Message{{
		Role:  sigil.RoleAssistant,
		Parts: parts,
	}}
}

func inputMessages(info a3.RunInfo, opts Options) []sigil.Message {
	if !opts.CapturePromptInput || info.Prompt == "" {
		return nil
	}
	return []sigil.Message{sigil.UserTextMessage(info.Prompt)}
}

func startMetadata(info a3.RunInfo) map[string]any {
	metadata := make(map[string]any, 8)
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
	if info.PID != 0 {
		metadata["pid"] = info.PID
	}
	if info.PGID != 0 {
		metadata["pgid"] = info.PGID
	}
	if info.CommandPath != "" {
		metadata["command_path"] = info.CommandPath
	}
	if info.CommandArgCount != 0 {
		metadata["command_arg_count"] = info.CommandArgCount
	}
	return metadata
}

func stderrSummary(stderr string) (string, bool) {
	stderr = strings.TrimSpace(stderr)
	if stderr == "" {
		return "", false
	}

	summary := stderr
	truncated := false
	if idx := strings.IndexAny(summary, "\r\n"); idx >= 0 {
		summary = summary[:idx]
		truncated = true
	}
	runes := []rune(summary)
	if len(runes) > stderrSummaryLimit {
		summary = string(runes[:stderrSummaryLimit])
		truncated = true
	}
	return summary, truncated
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
