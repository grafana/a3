package a3

import "context"

type multiHandler struct {
	handlers []RunHandler
}

// MultiHandler fans run lifecycle callbacks out to each handler. Nil handlers
// are ignored, and handler panics are isolated from the run and other handlers.
func MultiHandler(handlers ...RunHandler) RunHandler {
	filtered := make([]RunHandler, 0, len(handlers))
	for _, handler := range handlers {
		if handler == nil {
			continue
		}
		if multi, ok := handler.(*multiHandler); ok {
			filtered = append(filtered, multi.handlers...)
			continue
		}
		filtered = append(filtered, handler)
	}
	switch len(filtered) {
	case 0:
		return nil
	case 1:
		return filtered[0]
	default:
		return &multiHandler{handlers: filtered}
	}
}

func (h *multiHandler) RunStarted(ctx context.Context, info RunInfo) context.Context {
	contexts := make([]context.Context, len(h.handlers))
	for i, handler := range h.handlers {
		contexts[i] = safeRunStarted(handler, ctx, info)
	}
	return context.WithValue(ctx, h, contexts)
}

func (h *multiHandler) RunEvent(ctx context.Context, event RunEvent) {
	contexts, _ := ctx.Value(h).([]context.Context)
	for i, handler := range h.handlers {
		handlerCtx := ctx
		if i < len(contexts) && contexts[i] != nil {
			handlerCtx = contexts[i]
		}
		safeRunEvent(handler, handlerCtx, event)
	}
}

func (h *multiHandler) RunFinished(ctx context.Context, result RunResult) {
	contexts, _ := ctx.Value(h).([]context.Context)
	for i, handler := range h.handlers {
		handlerCtx := ctx
		if i < len(contexts) && contexts[i] != nil {
			handlerCtx = contexts[i]
		}
		safeRunFinished(handler, handlerCtx, result)
	}
}

func safeRunStarted(handler RunHandler, ctx context.Context, info RunInfo) (handlerCtx context.Context) {
	if handler == nil {
		return ctx
	}
	handlerCtx = ctx
	defer func() {
		if recover() != nil {
			handlerCtx = ctx
		}
		if handlerCtx == nil {
			handlerCtx = ctx
		}
	}()
	return handler.RunStarted(ctx, info)
}

func safeRunEvent(handler RunHandler, ctx context.Context, event RunEvent) {
	if handler == nil {
		return
	}
	defer func() {
		_ = recover()
	}()
	handler.RunEvent(ctx, event)
}

func safeRunFinished(handler RunHandler, ctx context.Context, result RunResult) {
	if handler == nil {
		return
	}
	defer func() {
		_ = recover()
	}()
	handler.RunFinished(ctx, result)
}
