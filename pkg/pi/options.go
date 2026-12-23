// Package pi contains configuration specific to the Pi provider.
//

package pi

// Options configures one Pi turn.
type Options struct {
	// Compact runs Pi's RPC compact command instead of sending the prompt:
	// Pi summarizes the session, and the next turn continues from the
	// summary. Pi's prompt command runs only extension commands, so a
	// /compact prompt would reach the model as text.
	Compact bool
	// CompactInstructions tell Pi what the summary keeps. Empty uses Pi's
	// default.
	CompactInstructions string
	// ForkBefore is the ID of a user message entry in the resumed session.
	// Before the turn's prompt, Pi forks the session before that message:
	// the fork keeps the entries before it, and the turn runs in the fork,
	// which becomes the continuation. It needs Request.Continuation.
	ForkBefore string
	// NavigateTo is an entry ID in the resumed session's tree. Before the
	// turn's prompt, a3 invokes NavigateCommand so Pi moves its leaf pointer to
	// that point inside the same session file. It needs Request.Continuation
	// and NavigateCommand.
	NavigateTo      string
	NavigateCommand string
	// SetModel applies provider/modelId over RPC set_model before the turn's
	// prompt so resumed or navigated sessions always run on the selected model.
	SetModel string
	// ThinkingLevel applies Pi's RPC set_thinking_level after SetModel (because
	// set_model resets thinking to the target model's default) and before the
	// turn's prompt.
	ThinkingLevel string
	// ReadTurnEntries emits session entries before the prompt and after the
	// turn settles, through a3.SessionTreeEvent. The first event's LeafID
	// identifies the last entry before the prompt.
	ReadTurnEntries bool
}
