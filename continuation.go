package a3

// Continuation is the selected provider's opaque native session or thread ID.
// Request.Provider determines which provider interprets the value.
//
// A completed [Result] returns its Continuation. Pass that value to a later
// [Request] for the same provider to resume the native provider session:
//
//	first, err := client.Ask(ctx, a3.Request{
//		Provider: a3.Codex,
//		Prompt:   "Inspect this repository.",
//	})
//	if err != nil {
//		return err
//	}
//	second, err := client.Ask(ctx, a3.Request{
//		Provider:     a3.Codex,
//		Continuation: first.Continuation,
//		Prompt:       "Now summarize the findings.",
//	})
//
// Callers that already have a provider-native ID can convert it directly:
//
//	continuation := a3.Continuation(threadID)
//
// Continuation values produced by older a3 releases encoded a bundle of IDs
// for several providers. Migrate persisted bundles by extracting the ID for the
// Request.Provider before upgrading; a3 intentionally does not guess whether an
// opaque string is a legacy bundle or a valid native ID.
type Continuation string

// String returns the provider-native session or thread ID.
func (id Continuation) String() string {
	return string(id)
}
