package a3

import "context"

func safeConversationHooks(hooks ConversationHooks, ctx context.Context, event ConversationLifecycleEvent) (nextCtx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	if hooks == nil {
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
	return hooks(ctx, event)
}
