// Package a3log provides slog-based lifecycle logging for a3 processes.
package a3log

import (
	"context"
	"log/slog"

	"github.com/grafana/a3"
)

type conversationLogger struct {
	logger *slog.Logger
}

// NewConversationHooks returns dependency-light A3 conversation lifecycle
// callbacks that write structured logs. Prompt, stdout, and stderr content are
// not logged by default.
func NewConversationHooks(logger *slog.Logger) a3.ConversationHooks {
	if logger == nil {
		logger = slog.Default()
	}
	return (&conversationLogger{logger: logger}).hooks
}

func (h *conversationLogger) hooks(ctx context.Context, event a3.ConversationLifecycleEvent) context.Context {
	switch event.Kind {
	case a3.ConversationLifecycleStarted:
		return h.started(ctx, event.Started)
	case a3.ConversationLifecycleActivity:
		h.activity(ctx, event.Activity)
	case a3.ConversationLifecycleFinished:
		h.finished(ctx, event.Finished)
	}
	return ctx
}

func (h *conversationLogger) started(ctx context.Context, info a3.ConversationInfo) context.Context {
	ctx = logContext(ctx)
	h.logger.LogAttrs(ctx, slog.LevelInfo, "a3 conversation started", startAttrs(info)...)
	return context.WithValue(ctx, runKey{}, runMeta{
		ID:       info.ID,
		Provider: info.Provider,
	})
}

func (h *conversationLogger) activity(ctx context.Context, event a3.Event) {
	ctx = logContext(ctx)
	attrs := runAttrs(metaFromContext(ctx))
	attrs = append(attrs,
		slog.String("event_type", string(event.Type)),
		slog.Time("event_time", event.Time),
		slog.Int("event_bytes", len(event.Data)),
	)
	h.logger.LogAttrs(ctx, slog.LevelInfo, "a3 conversation activity", attrs...)
}

func (h *conversationLogger) finished(ctx context.Context, result a3.Result) {
	ctx = logContext(ctx)
	meta := metaFromContext(ctx)
	if result.ID != "" {
		meta.ID = result.ID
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
	h.logger.LogAttrs(ctx, level, "a3 conversation finished", attrs...)
}

type runKey struct{}

type runMeta struct {
	ID       string
	Provider a3.Provider
}

func startAttrs(info a3.ConversationInfo) []slog.Attr {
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
	if info.ConversationRefs != "" {
		attrs = append(attrs, slog.String("conversation_refs", info.ConversationRefs.String()))
	}
	return attrs
}

func runAttrs(meta runMeta) []slog.Attr {
	attrs := make([]slog.Attr, 0, 2)
	if meta.ID != "" {
		attrs = append(attrs, slog.String("id", meta.ID))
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
