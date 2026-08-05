package a3

import (
	"context"

	core "github.com/grafana/a3/pkg/a3"
)

// Public data and lifecycle types are aliases of the implementation package,
// so callers use one model whether they enter through the primary package or a
// compatibility integration that still imports pkg/a3.
type (
	ActivityEvent    = core.ActivityEvent
	ActivityKind     = core.ActivityKind
	ActivityStatus   = core.ActivityStatus
	Client           = core.Client
	CommandSpec      = core.CommandSpec
	ConversationID   = core.ConversationID
	Event            = core.Event
	EventType        = core.EventType
	O11y             = core.O11y
	O11yBackend      = core.O11yBackend
	Option           = core.Option
	Process          = core.Process
	ProcessEvent     = core.ProcessEvent
	ProcessHandler   = core.ProcessHandler
	ProcessInfo      = core.ProcessInfo
	ProcessState     = core.ProcessState
	ProcessSupport   = core.ProcessSupport
	Provider         = core.Provider
	ProviderInfo     = core.ProviderInfo
	Request          = core.Request
	Result           = core.Result
	Sandbox          = core.Sandbox
	StreamEvent      = core.StreamEvent
	TaskFileDefaults = core.TaskFileDefaults
	TextEvent        = core.TextEvent
)

// Provider names keep the primary request surface concise.
const (
	Claude   Provider = core.ProviderClaude
	Codex    Provider = core.ProviderCodex
	Gemini   Provider = core.ProviderGemini
	Cursor   Provider = core.ProviderCursor
	Qwen     Provider = core.ProviderQwen
	Opencode Provider = core.ProviderOpencode
	Pi       Provider = core.ProviderPi
	TestEcho Provider = core.ProviderTestEcho
)

const (
	SandboxReadOnly         = core.SandboxReadOnly
	SandboxWorkspaceWrite   = core.SandboxWorkspaceWrite
	SandboxDangerFullAccess = core.SandboxDangerFullAccess

	O11yGrafanaAgent = core.O11yGrafanaAgent

	EventStarted = core.EventStarted
	EventStdout  = core.EventStdout
	EventStderr  = core.EventStderr
	EventExit    = core.EventExit

	ProcessStateQueued    = core.ProcessStateQueued
	ProcessStateRunning   = core.ProcessStateRunning
	ProcessStateCompleted = core.ProcessStateCompleted
	ProcessStateFailed    = core.ProcessStateFailed
	ProcessStateStopped   = core.ProcessStateStopped

	ActivityKindReasoning      = core.ActivityKindReasoning
	ActivityKindPlan           = core.ActivityKindPlan
	ActivityKindCommand        = core.ActivityKindCommand
	ActivityKindFileChange     = core.ActivityKindFileChange
	ActivityKindTool           = core.ActivityKindTool
	ActivityKindWebSearch      = core.ActivityKindWebSearch
	ActivityKindImage          = core.ActivityKindImage
	ActivityKindWaiting        = core.ActivityKindWaiting
	ActivityKindContext        = core.ActivityKindContext
	ActivityKindDelegatedAgent = core.ActivityKindDelegatedAgent

	ActivityStatusRunning   = core.ActivityStatusRunning
	ActivityStatusCompleted = core.ActivityStatusCompleted
	ActivityStatusFailed    = core.ActivityStatusFailed
	ActivityStatusStopped   = core.ActivityStatusStopped
)

var (
	ErrUnknownProvider         = core.ErrUnknownProvider
	ErrUnknownO11yBackend      = core.ErrUnknownO11yBackend
	ErrO11yUnsupportedProvider = core.ErrO11yUnsupportedProvider
	ErrO11yInvalidTag          = core.ErrO11yInvalidTag
	ErrO11yTagsWithoutWrap     = core.ErrO11yTagsWithoutWrap
	ErrInvalidConversationID   = core.ErrInvalidConversationID
	ErrClientClosed            = core.ErrClientClosed
	ErrQueueFull               = core.ErrQueueFull
	ErrStopped                 = core.ErrStopped
	ErrInterruptUnsupported    = core.ErrInterruptUnsupported
	ErrInterruptUnavailable    = core.ErrInterruptUnavailable
)

// New returns a client with the supplied options. Call Close on the returned
// client when it is no longer needed to stop and release owned processes.
func New(opts ...Option) *Client {
	client, _ := core.NewClient(opts...)
	return client
}

// WithHandler registers a best-effort process lifecycle handler.
func WithHandler(handler ProcessHandler) Option {
	return core.WithHandler(handler)
}

// WithMaxConcurrent limits how many provider processes run at once.
func WithMaxConcurrent(n int) Option {
	return core.WithMaxConcurrent(n)
}

// WithStateDir stores process state in dir instead of the default directory.
func WithStateDir(dir string) Option {
	return core.WithStateDir(dir)
}

// EncodeConversation combines provider continuation tokens into one ID.
func EncodeConversation(values map[string]string) ConversationID {
	return core.EncodeConversation(values)
}

// DiscoverProviders reports production provider CLI availability.
func DiscoverProviders(ctx context.Context) ([]ProviderInfo, error) {
	return core.DiscoverProviders(ctx)
}

// ListProcesses reads persisted process state from stateDir.
func ListProcesses(stateDir string) ([]ProcessInfo, error) {
	return core.ListProcesses(stateDir)
}

// SignalProcess sends a graceful or forceful signal to a persisted process.
func SignalProcess(stateDir, id string, hard bool) error {
	return core.SignalProcess(stateDir, id, hard)
}

// LoadTaskFile reads a YAML task file into a request.
func LoadTaskFile(path string) (Request, error) {
	return core.LoadTaskFile(path)
}

// LoadTaskFileWithDefaults reads a YAML task file and applies fallback values.
func LoadTaskFileWithDefaults(path string, defaults TaskFileDefaults) (Request, error) {
	return core.LoadTaskFileWithDefaults(path, defaults)
}
