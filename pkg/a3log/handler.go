// Package a3log provides slog-based lifecycle logging for a3 runs.
package a3log

import (
	"context"
	"log/slog"

	"github.com/grafana/a3/pkg/a3"
)

var _ a3.RunHandler = (*Handler)(nil)

// Handler logs a3 run lifecycle callbacks with the standard library slog API.
type Handler struct {
	logger *slog.Logger
}

// NewHandler returns a dependency-light a3 run handler that writes structured
// lifecycle logs. Prompt, stdout, and stderr content are not logged by default.
func NewHandler(logger *slog.Logger) *Handler {
	if logger == nil {
		logger = slog.Default()
	}
	return &Handler{logger: logger}
}

// RunStarted logs the run metadata and returns a context carrying stable run
// identity for later RunEvent callbacks.
func (h *Handler) RunStarted(ctx context.Context, info a3.RunInfo) context.Context {
	ctx = logContext(ctx)
	h.logger.LogAttrs(ctx, slog.LevelInfo, "a3 run started", startAttrs(info)...)
	return context.WithValue(ctx, runKey{}, runMeta{
		ID:       info.ID,
		Provider: info.Provider,
	})
}

// RunEvent logs event metadata without logging raw event data.
func (h *Handler) RunEvent(ctx context.Context, event a3.RunEvent) {
	ctx = logContext(ctx)
	attrs := runAttrs(metaFromContext(ctx))
	attrs = append(attrs,
		slog.String("event_type", string(event.Type)),
		slog.Time("event_time", event.Time),
		slog.Int("event_bytes", len(event.Data)),
	)
	h.logger.LogAttrs(ctx, slog.LevelInfo, "a3 run event", attrs...)
}

// RunFinished logs the final run result without logging raw output content.
func (h *Handler) RunFinished(ctx context.Context, result a3.RunResult) {
	ctx = logContext(ctx)
	meta := metaFromContext(ctx)
	if result.RunID != "" {
		meta.ID = result.RunID
	}
	if result.Provider != "" {
		meta.Provider = result.Provider
	}

	status := "succeeded"
	level := slog.LevelInfo
	if result.ExitCode != 0 {
		status = "failed"
		level = slog.LevelWarn
	}
	attrs := runAttrs(meta)
	attrs = append(attrs,
		slog.String("status", status),
		slog.Int("exit_code", result.ExitCode),
		slog.Int("stdout_bytes", len(result.Output)),
		slog.Int("stderr_bytes", len(result.Stderr)),
	)
	if !result.StartedAt.IsZero() {
		attrs = append(attrs, slog.Time("started_at", result.StartedAt))
	}
	if !result.FinishedAt.IsZero() {
		attrs = append(attrs, slog.Time("finished_at", result.FinishedAt))
	}
	if result.Duration != 0 {
		attrs = append(attrs, slog.Int64("duration_ms", result.Duration.Milliseconds()))
	}
	if len(result.OutputLogPaths) > 0 {
		attrs = append(attrs, slog.Any("output_log_paths", result.OutputLogPaths))
	}
	h.logger.LogAttrs(ctx, level, "a3 run finished", attrs...)
}

type runKey struct{}

type runMeta struct {
	ID       string
	Provider a3.Provider
}

func startAttrs(info a3.RunInfo) []slog.Attr {
	attrs := runAttrs(runMeta{ID: info.ID, Provider: info.Provider})
	attrs = append(attrs,
		slog.String("status", info.Status),
		slog.String("workdir", info.Workdir),
		slog.Time("started_at", info.StartedAt),
		slog.Time("updated_at", info.UpdatedAt),
		slog.Int("pid", info.PID),
		slog.Int("pgid", info.PGID),
	)
	if info.Name != "" {
		attrs = append(attrs, slog.String("name", info.Name))
	}
	if info.Conversation != "" {
		attrs = append(attrs, slog.String("conversation", info.Conversation.String()))
	}
	return attrs
}

func runAttrs(meta runMeta) []slog.Attr {
	attrs := make([]slog.Attr, 0, 2)
	if meta.ID != "" {
		attrs = append(attrs, slog.String("run_id", meta.ID))
	}
	if meta.Provider != "" {
		attrs = append(attrs, slog.String("provider", string(meta.Provider)))
	}
	return attrs
}

func metaFromContext(ctx context.Context) runMeta {
	meta, _ := ctx.Value(runKey{}).(runMeta)
	return meta
}

func logContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}
