// Package claude contains configuration specific to the Claude Code provider.
//

package claude

// Options configures the Claude Code provider.
type Options struct {
	// SkillCommand is the final text block of the initial user message, after
	// Prompt and Images. Claude Code runs a skill when /name starts a text
	// block. Empty adds no block; follow-up messages never repeat it.
	SkillCommand string
	// PlanExitPermissionMode is the permission mode Claude Code takes when the
	// user approves its plan, such as "acceptEdits" or "bypassPermissions".
	// Empty leaves the mode to Claude Code, which returns to "default".
	PlanExitPermissionMode string
}
