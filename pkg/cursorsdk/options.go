// Package cursorsdk contains configuration specific to the CursorSDK
// provider, which runs Cursor's local agent through the official @cursor/sdk
// package in a Node worker.
//

package cursorsdk

// Mode is the conversation mode of one run.
type Mode string

const (
	// ModeAgent lets the agent change files and run commands.
	ModeAgent Mode = "agent"
	// ModePlan makes the agent investigate and propose a plan with its
	// createPlan tool, without changing files.
	ModePlan Mode = "plan"
)

// Sandbox selects an explicit sandbox override or the SDK's own default.
type Sandbox string

const (
	// SandboxDefault omits the override and uses the installed SDK's policy.
	// It does not promise sandboxing; the SDK and user configuration decide.
	SandboxDefault Sandbox = ""
	// SandboxEnabled explicitly enables the SDK sandbox.
	SandboxEnabled Sandbox = "enabled"
	// SandboxDisabled explicitly disables the SDK sandbox.
	SandboxDisabled Sandbox = "disabled"
)

// SettingSource is one layer of the user's Cursor settings that the agent
// loads: rules, skills, hooks, MCP servers and plugins.
type SettingSource string

const (
	SettingProject SettingSource = "project"
	SettingUser    SettingSource = "user"
	SettingTeam    SettingSource = "team"
	SettingMDM     SettingSource = "mdm"
	SettingPlugins SettingSource = "plugins"
)

// Options configure one CursorSDK conversation. Request.CommandPath is the
// Node executable that runs the worker.
type Options struct {
	// SDKDir is the folder whose node_modules holds @cursor/sdk and its
	// platform package. Defaults to A3_CURSOR_SDK_DIR.
	SDKDir string
	// APIKey is a Cursor user API key. It travels to the worker on stdin,
	// never in argv or the environment. Empty lets the SDK use
	// CURSOR_API_KEY or its own stored sign-in.
	APIKey string
	// Mode is the run's conversation mode. Empty is ModeAgent.
	Mode Mode
	// Sandbox selects the sandbox policy. Zero/SandboxDefault leaves the SDK
	// default untouched; it is not a guarantee of sandboxing. Explicit Enabled
	// confines commands to Cursor's sandbox, which cannot ask to leave it.
	Sandbox Sandbox
	// LocalNetwork lets a sandboxed command bind and reach loopback
	// addresses (127.0.0.0/8, ::1 and localhost), so a local server can
	// start and answer. Other network and the file limits stay. The SDK has
	// no option for it, so the worker runs Cursor's sandbox helper through a
	// script that adds a loopback-only network policy. It needs Sandbox, and
	// a shell: on Windows loopback stays blocked. Requires SandboxEnabled.
	LocalNetwork bool
	// AutoReview lets Cursor's classifier approve the actions the sandbox
	// would refuse when it judges them routine. Requires SandboxEnabled.
	AutoReview bool
	// SettingSources are the settings layers to load. Empty loads none.
	SettingSources []SettingSource
	// Summarize compacts the conversation with the SDK's summarize instead of
	// sending Request.Prompt. It needs a Continuation.
	Summarize bool
}
