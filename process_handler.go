package a3

import "context"

type handlerGroup struct {
	handlers []ProcessHandler
}

// multiHandler fans process lifecycle callbacks out to each handler. Nil handlers
// are ignored, and handler panics are isolated from the process and other handlers.
func multiHandler(handlers ...ProcessHandler) ProcessHandler {
	filtered := make([]ProcessHandler, 0, len(handlers))
	for _, handler := range handlers {
		if handler == nil {
			continue
		}
		if multi, ok := handler.(*handlerGroup); ok {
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
		return &handlerGroup{handlers: filtered}
	}
}

func (h *handlerGroup) Started(ctx context.Context, info ProcessInfo) context.Context {
	contexts := make([]context.Context, len(h.handlers))
	for i, handler := range h.handlers {
		contexts[i] = safeStarted(handler, ctx, info)
	}
	return context.WithValue(ctx, h, contexts)
}

func (h *handlerGroup) Event(ctx context.Context, event Event) {
	contexts, _ := ctx.Value(h).([]context.Context)
	for i, handler := range h.handlers {
		handlerCtx := ctx
		if i < len(contexts) && contexts[i] != nil {
			handlerCtx = contexts[i]
		}
		safeEvent(handler, handlerCtx, event)
	}
}

func (h *handlerGroup) Finished(ctx context.Context, result Result) {
	contexts, _ := ctx.Value(h).([]context.Context)
	for i, handler := range h.handlers {
		handlerCtx := ctx
		if i < len(contexts) && contexts[i] != nil {
			handlerCtx = contexts[i]
		}
		safeFinished(handler, handlerCtx, result)
	}
}

func safeStarted(handler ProcessHandler, ctx context.Context, info ProcessInfo) (handlerCtx context.Context) {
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
	return handler.Started(ctx, info)
}

func safeEvent(handler ProcessHandler, ctx context.Context, event Event) {
	if handler == nil {
		return
	}
	defer func() {
		_ = recover()
	}()
	handler.Event(ctx, event)
}

func safeFinished(handler ProcessHandler, ctx context.Context, result Result) {
	if handler == nil {
		return
	}
	defer func() {
		_ = recover()
	}()
	handler.Finished(ctx, result)
}
