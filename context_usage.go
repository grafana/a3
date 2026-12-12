package a3

import "github.com/grafana/a3/internal/providers"

// appendContextUsage delivers a context window report in stream order.
func (r *Conversation) appendContextUsage(usage providers.ContextUsage) {
	if usage.Used <= 0 && usage.Limit <= 0 {
		return
	}
	event := ContextUsageEvent{
		ThreadID: ThreadID(usage.ThreadID), Used: usage.Used, Input: usage.Input, Limit: usage.Limit,
		PromptCacheTTL: usage.PromptCacheTTL,
	}
	for _, category := range usage.Categories {
		event.Categories = append(event.Categories, ContextCategory{ID: category.ID, Tokens: category.Tokens})
	}
	r.deliverStreamOperation(func() string {
		r.streamMu.Lock()
		defer r.streamMu.Unlock()
		r.appendStreamLocked(event)
		return ""
	})
}
