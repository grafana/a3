// Package codex contains configuration specific to the Codex provider.
package codex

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

// Options configures the Codex provider.
type Options struct {
	// Sandbox selects the Codex app-server sandbox policy. Empty uses Codex's
	// default policy.
	Sandbox Sandbox
}

// WithSandbox returns Codex options with the requested sandbox policy.
func WithSandbox(sandbox Sandbox) Options {
	return Options{Sandbox: sandbox}
}
