package a3

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"
)

// Provider names the coding-agent CLI integration a request should run.
//
// Production providers map to real executables such as claude, codex, or pi.
// ProviderTestEcho is reserved for tests and examples that need deterministic
// local process behavior.
type Provider string

const (
	// ProviderClaude runs the Claude CLI.
	ProviderClaude Provider = "claude"
	// ProviderCodex runs the Codex CLI.
	ProviderCodex Provider = "codex"
	// ProviderGemini runs the Gemini CLI.
	ProviderGemini Provider = "gemini"
	// ProviderQwen runs the Qwen CLI.
	ProviderQwen Provider = "qwen"
	// ProviderOpencode runs the OpenCode CLI.
	ProviderOpencode Provider = "opencode"
	// ProviderPi runs Pi through its JSONL RPC transport.
	ProviderPi Provider = "pi"
	// ProviderTestEcho runs the internal deterministic echo helper.
	ProviderTestEcho Provider = "testecho"
)

// Request describes one coding-agent process.
//
// A Request is a snapshot: Start, Ask, Pool, and task loading copy the values
// they need and do not observe later mutations. Prompt is the initial user
// message. ExtraArgs are native provider arguments and are passed after the
// arguments managed by a3.
type Request struct {
	// Provider selects the coding-agent CLI to run.
	Provider Provider
	// Prompt is the initial user message.
	Prompt string
	// Workdir is the child process working directory. Empty means the current
	// process working directory at Start time.
	Workdir string
	// CommandPath overrides the provider executable path.
	CommandPath string
	// Conversation carries provider-specific continuation state.
	Conversation ConversationID
	// ExtraArgs are provider-native arguments appended after a3-managed args.
	ExtraArgs []string
	// Env contains KEY=value additions for the child process environment.
	Env []string
	// OutputLogDir enables raw stdout/stderr capture into timestamped log files.
	OutputLogDir string
	// O11y optionally runs the provider CLI under an agent o11y launcher. Only
	// providers the selected backend knows how to launch can be wrapped.
	O11y O11y

	// TestEchoMode selects the internal test echo behavior. It is ignored by
	// production providers.
	TestEchoMode string
}

// O11y configures optional wrapping through an agent o11y launcher.
//
// When Enabled is true, BuildCommand asks the selected Backend to launch the
// provider and forwards the original provider arguments after `--`. Backends
// only support providers they know how to start. Tags are backend-specific
// key=value labels attached to the captured process.
type O11y struct {
	// Enabled wraps the provider command with the selected o11y backend.
	Enabled bool
	// Backend selects the launcher integration. Empty means O11yGrafanaAgent.
	Backend O11yBackend
	// Tags are backend-specific key=value labels attached to the process.
	Tags []string
}

// O11yBackend identifies an o11y launcher integration.
//
// The empty value means the default backend, currently O11yGrafanaAgent.
type O11yBackend string

const (
	// O11yGrafanaAgent runs providers through grafana/agento11y.
	O11yGrafanaAgent O11yBackend = "grafana_agent"
)

// EventType classifies raw process lifecycle and stream events.
type EventType string

const (
	// EventStarted is emitted after the provider process starts.
	EventStarted EventType = "started"
	// EventStdout contains one decoded stdout line.
	EventStdout EventType = "stdout"
	// EventStderr contains one decoded stderr line.
	EventStderr EventType = "stderr"
	// EventExit is emitted after the process exits and buffers are captured.
	EventExit EventType = "exit"
)

// Event is a raw lifecycle callback payload for ProcessHandler.
//
// Stdout and Stderr events contain one decoded line of provider output in Data.
// EventExit is emitted after the process has finished and buffers are settled.
type Event struct {
	// Type classifies the lifecycle or stream event.
	Type EventType
	// Time is when a3 emitted the event.
	Time time.Time
	// Data is event-specific text, such as a stdout line or exit summary.
	Data string
}

// StreamEvent is one ordered provider-neutral process stream event.
//
// Implementations are closed to this package. Callers consume concrete
// TextEvent and ActivityEvent values with a type switch.
type StreamEvent interface {
	streamEvent()
}

// TextEvent is an incremental provider-neutral assistant text update.
//
// Delta is the newly available assistant text. Text is the complete assistant
// message accumulated so far for the process. Providers without native streaming
// still produce TextEvents, usually one event per stdout line or one final
// message, so callers can use the same API either way.
type TextEvent struct {
	// ID identifies the logical assistant stream that produced the text.
	ID string
	// Text is the full assistant message accumulated so far.
	Text string
	// Delta is the newly available assistant text for this event.
	Delta string
}

func (TextEvent) streamEvent() {}

// ActivityKind classifies provider-neutral coding-agent work.
type ActivityKind string

const (
	ActivityKindReasoning      ActivityKind = "reasoning"
	ActivityKindPlan           ActivityKind = "plan"
	ActivityKindCommand        ActivityKind = "command"
	ActivityKindFileChange     ActivityKind = "file-change"
	ActivityKindTool           ActivityKind = "tool"
	ActivityKindWebSearch      ActivityKind = "web-search"
	ActivityKindImage          ActivityKind = "image"
	ActivityKindWaiting        ActivityKind = "waiting"
	ActivityKindContext        ActivityKind = "context"
	ActivityKindDelegatedAgent ActivityKind = "delegated-agent"
)

// ActivityStatus describes the lifecycle state of an activity.
type ActivityStatus string

const (
	ActivityStatusRunning   ActivityStatus = "running"
	ActivityStatusCompleted ActivityStatus = "completed"
	ActivityStatusFailed    ActivityStatus = "failed"
	ActivityStatusStopped   ActivityStatus = "stopped"
)

// ActivityEvent is one provider-neutral coding-agent activity update.
//
// Providers reuse ID as an activity moves from running to a terminal status.
// TextOffset is the Unicode rune offset after assistant text emitted before the
// update, allowing a UI to position activity among streamed text.
type ActivityEvent struct {
	ID         string
	Kind       ActivityKind
	Status     ActivityStatus
	Label      string
	Detail     string
	TextOffset int
	Time       time.Time
}

func (ActivityEvent) streamEvent() {}

// Result is the settled outcome of a process.
//
// Message is the provider-neutral assistant response assembled from Stream.
// Output and Stderr preserve the raw captured process streams. ExitCode is
// always populated once Wait returns, even when the returned error is non-nil.
type Result struct {
	// ID is the durable process identifier.
	//
	// Process IDs look like a3-process-YYYYMMDDTHHMMSS-xxxxxxxxxxxx, where the
	// timestamp is UTC and the suffix is 12 lowercase hex characters.
	ID string
	// Provider is the provider used for the process.
	Provider Provider
	// Message is the provider-neutral assistant reply assembled from Stream.
	Message string
	// Output is the raw captured stdout, including line endings.
	Output string
	// Stderr is the raw captured stderr, including line endings.
	Stderr string
	// ExitCode is the process exit code, or -1 when no process code is available.
	ExitCode int
	// Conversation is the provider continuation state after the process.
	Conversation ConversationID
	// StartedAt is when the provider process started.
	StartedAt time.Time
	// FinishedAt is when the provider process and stream capture finished.
	FinishedAt time.Time
	// Duration is the elapsed time between StartedAt and FinishedAt.
	Duration time.Duration
	// OutputLogPaths maps stream names such as stdout and stderr to raw log files.
	OutputLogPaths map[string]string
}

// ProcessHandler receives lifecycle callbacks for a3 processes. Implementations are
// best-effort consumers such as logging, metrics, or telemetry handlers.
type ProcessHandler interface {
	// Started is called once when a process starts. The returned context is
	// passed to later callbacks for the same process.
	Started(context.Context, ProcessInfo) context.Context
	// Event is called for each lifecycle event emitted by the process.
	Event(context.Context, Event)
	// Finished is called once when the process has completed.
	Finished(context.Context, Result)
}

var (
	// ErrClientClosed is returned when a process is started after the cleanup
	// function returned by NewClient has closed the client.
	ErrClientClosed = errors.New("a3: client closed")
	// ErrStopped reports a process deliberately stopped by its owner, distinct
	// from a provider or protocol failure.
	ErrStopped = errors.New("a3: process stopped")
)

// Client starts and tracks coding-agent subprocesses.
//
// A Client is safe for concurrent use. It owns every Process it starts until the
// process finishes or the cleanup function returned by NewClient is called.
type Client struct {
	// StateDir stores process state for ListProcesses and SignalProcess. Empty uses the
	// default user state directory.
	StateDir string
	runner   processRunner
	handler  ProcessHandler

	// maxConcurrent caps how many provider subprocesses may run at once.
	// A value <= 0 means unlimited. sem is the counting semaphore enforcing
	// that cap; it is nil when the limit is unlimited.
	maxConcurrent int
	sem           chan struct{}

	// lifecycleMu prevents cleanup from taking its ownership snapshot while a
	// subprocess is being started and registered. Starts hold a read lock only
	// around that short admission window, so independent starts remain concurrent.
	lifecycleMu sync.RWMutex
	closed      chan struct{}

	mu      sync.Mutex
	tracked map[*Process]struct{}
	cleaned bool
}

// NewClient builds a Client and returns it alongside a cleanup function that
// tears down every subprocess the client started and is still tracking. Cleanup
// permanently closes the client, is safe to call more than once, and is an
// idempotent no-op on subsequent calls.
func NewClient(opts ...Option) (*Client, func() error) {
	c := &Client{
		maxConcurrent: 3,
		closed:        make(chan struct{}),
		tracked:       make(map[*Process]struct{}),
	}
	for _, opt := range opts {
		opt(c)
	}
	if c.runner == nil {
		c.runner = osProcessRunner{}
	}
	if c.maxConcurrent > 0 {
		c.sem = make(chan struct{}, c.maxConcurrent)
	}
	return c, c.cleanup
}

// track registers a Process so the client owns its lifecycle until the Process
// finishes naturally or cleanup tears it down.
func (c *Client) track(process *Process) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tracked[process] = struct{}{}
}

// untrack removes a Process once it has finished on its own.
func (c *Client) untrack(process *Process) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.tracked, process)
}

// release frees one concurrency slot. It is paired 1:1 with the acquire in
// start and is a no-op when the limit is unlimited.
func (c *Client) release() {
	if c.sem != nil {
		<-c.sem
	}
}

// trackedCount reports how many processes the client is still tracking.
func (c *Client) trackedCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.tracked)
}

// cleanup kills every still-tracked Process and stops tracking it. It is safe to
// call more than once; calls after the first are no-ops.
func (c *Client) cleanup() error {
	c.lifecycleMu.Lock()
	c.mu.Lock()
	if c.cleaned {
		c.mu.Unlock()
		c.lifecycleMu.Unlock()
		return nil
	}
	c.cleaned = true
	close(c.closed)
	processes := make([]*Process, 0, len(c.tracked))
	for process := range c.tracked {
		processes = append(processes, process)
	}
	c.tracked = make(map[*Process]struct{})
	c.mu.Unlock()
	c.lifecycleMu.Unlock()

	for _, process := range processes {
		if err := process.Kill(context.Background()); err != nil {
			return err
		}
	}
	return nil
}

// Option customizes a Client built by NewClient.
type Option func(*Client)

// WithStateDir stores process state in dir instead of the default user state
// directory.
func WithStateDir(dir string) Option {
	return func(c *Client) { c.StateDir = dir }
}

// WithProcessRunner replaces subprocess startup. It is mainly for tests and
// alternate process supervisors inside this package.
func WithProcessRunner(r processRunner) Option {
	return func(c *Client) { c.runner = r }
}

// WithHandler registers a best-effort process lifecycle handler. The option is
// additive; pass it more than once to call multiple handlers for every process.
func WithHandler(handler ProcessHandler) Option {
	return func(c *Client) {
		c.handler = MultiHandler(c.handler, handler)
	}
}

// WithMaxConcurrent limits how many provider subprocesses the client runs at
// once. Additional starts block until a slot frees. A value <= 0 disables the
// limit (unlimited). The default is 3.
func WithMaxConcurrent(n int) Option {
	return func(c *Client) { c.maxConcurrent = n }
}

// Ask runs one request to completion and returns the final result.
//
// Use Start when the caller needs streaming output, interactive input, or
// explicit stopping. Ask closes provider input after submitting the request.
func (c *Client) Ask(ctx context.Context, req Request) (Result, error) {
	process, err := c.Start(ctx, req)
	if err != nil {
		return Result{}, err
	}
	prompt := ""
	if askUsesStdin(req) {
		prompt = req.Prompt
	}
	input := process.Input()
	if prompt != "" {
		if _, err := io.WriteString(input, prompt); err != nil {
			_ = process.Kill(context.Background())
			return Result{}, err
		}
	}
	if err := input.Close(); err != nil {
		_ = process.Kill(context.Background())
		return Result{}, err
	}
	result, waitErr := process.Wait(ctx)
	return result, waitErr
}

func askUsesStdin(req Request) bool {
	return req.Provider == ProviderTestEcho && req.Prompt != "" && (req.TestEchoMode == "" || req.TestEchoMode == "echo")
}
