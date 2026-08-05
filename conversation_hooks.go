package a3

import "context"

func safeHook(hook Hook, ctx context.Context, event LifecycleEvent) (nextCtx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	if hook == nil {
		return ctx
	}
	nextCtx = ctx
	defer func() {
		if recover() != nil {
			nextCtx = ctx
		}
		if nextCtx == nil {
			nextCtx = ctx
		}
	}()
	return hook(ctx, event)
}
