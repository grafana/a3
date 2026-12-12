// Package codex contains configuration specific to the Codex provider.
package codex

import "encoding/json"

// Sandbox is a Codex app-server sandbox policy.
type Sandbox string

const (
	// SandboxReadOnly permits reads but prevents workspace writes.
	SandboxReadOnly Sandbox = "read-only"
	// SandboxWorkspaceWrite permits writes within the workspace.
	SandboxWorkspaceWrite Sandbox = "workspace-write"
	// SandboxDangerFullAccess disables filesystem sandbox restrictions.
	SandboxDangerFullAccess Sandbox = "danger-full-access"
)

// ApprovalPolicy is when Codex asks before it acts.
type ApprovalPolicy string

const (
	// ApprovalUntrusted asks before every command that Codex does not trust.
	ApprovalUntrusted ApprovalPolicy = "untrusted"
	// ApprovalOnRequest lets the model decide when to ask.
	ApprovalOnRequest ApprovalPolicy = "on-request"
	// ApprovalNever never asks. A request that needs approval is refused.
	ApprovalNever ApprovalPolicy = "never"
)

// ApprovalsReviewer is who answers Codex approval requests.
type ApprovalsReviewer string

const (
	// ReviewerUser sends approval requests to the interaction handler.
	ReviewerUser ApprovalsReviewer = "user"
	// ReviewerAutoReview lets a Codex subagent approve or deny low-risk
	// requests. The rest reach the interaction handler.
	ReviewerAutoReview ApprovalsReviewer = "auto_review"
)

// Options configures the Codex provider.
type Options struct {
	// ForkOnBusy permits resuming a busy thread by forking its history.
	// The default reports a3.ErrSessionBusy and preserves the requested session.
	ForkOnBusy bool
	// Sandbox selects the Codex app-server sandbox policy. Empty uses Codex's
	// default policy.
	Sandbox Sandbox
	// Ephemeral asks the app server not to persist or return conversation state
	// for a fresh thread. It cannot be combined with a resumed continuation.
	Ephemeral bool
	// Overrides supplies optional native configuration and named skills.
	Overrides *Overrides
	// DeveloperInstructions are appended to Codex's own instructions for the
	// thread.
	DeveloperInstructions string
	// ApprovalPolicy is sent in thread/start and thread/resume. Empty sends
	// ApprovalOnRequest.
	ApprovalPolicy ApprovalPolicy
	// ApprovalsReviewer is sent in thread/start and thread/resume. Empty
	// leaves Codex's default, ReviewerUser.
	ApprovalsReviewer ApprovalsReviewer
	// Compact compacts the resumed thread with thread/compact/start instead
	// of starting a turn with the prompt. It needs a continuation.
	Compact bool
	// CollaborationMode sends the turn in Codex's "plan" or "default"
	// collaboration mode. Empty keeps the thread's mode. The thread's model
	// and effort fill the mode's settings, which Codex requires.
	CollaborationMode string
	// RevertBeforeTurn rewinds the resumed thread to before this Codex turn
	// ID, with thread/revert, before the prompt's turn starts. The reverted
	// turns leave the thread's history; their file changes stay. It needs a
	// continuation.
	RevertBeforeTurn string
}

// Skill is one Codex skill a turn uses: its name and its SKILL.md.
type Skill struct {
	Name string
	Path string
}

// WithSandbox returns Codex options with the requested sandbox policy.
func WithSandbox(sandbox Sandbox) Options {
	return Options{Sandbox: sandbox}
}

// Overrides holds optional native Codex configuration and named skills.
// Options remains comparable when selecting or comparing provider settings.
type Overrides struct {
	// Config holds config.toml overrides keyed by dotted path. Values travel
	// over stdin, never argv or the environment.
	Config map[string]json.RawMessage
	// Skills are named skills included with the prompt.
	Skills []Skill
}
