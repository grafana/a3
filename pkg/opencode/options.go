// Package opencode contains configuration specific to the OpenCode provider.
//

package opencode

// Options configures one OpenCode turn.
type Options struct {
	// RewindAfterMessage rewinds the resumed session to just after this
	// message, such as the last message of an earlier turn. a3 forks the
	// session before the first user message that follows it, through the
	// server OpenCode starts for its ACP agent, and continues in the fork,
	// whose ID becomes the continuation. The old session keeps every turn.
	// It needs a Continuation.
	RewindAfterMessage string
}
