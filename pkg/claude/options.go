// Package claude contains configuration specific to the Claude Code provider.
//

package claude

// Options configures the Claude Code provider.
type Options struct {
	// PlanExitPermissionMode is the permission mode Claude Code takes when the
	// user approves its plan, such as "acceptEdits" or "bypassPermissions".
	// Empty leaves the mode to Claude Code, which returns to "default".
	PlanExitPermissionMode string
}
