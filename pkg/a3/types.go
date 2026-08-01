package a3

import (
	"context"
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

// Request describes one coding-agent run.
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

	// O11y optionally runs the provider CLI under an agent observability
	// launcher. Only providers the selected backend knows how to launch can be
	// wrapped.
	O11y O11y

	// TestEchoMode selects the internal test echo behavior. It is ignored by
	// production providers.
	TestEchoMode string
}

// O11y configures optional wrapping through an agent observability launcher.
//
// When Enabled is true, BuildCommand asks the selected Backend to launch the
// provider and forwards the original provider arguments after `--`. Backends
// only support providers they know how to start. Tags are backend-specific
// key=value labels attached to the captured run.
type O11y struct {
	// Enabled wraps the provider command with the selected o11y backend.
	Enabled bool
	// Backend selects the launcher integration. Empty means O11yGrafanaAgent.
	Backend O11yBackend
	// Tags are backend-specific key=value labels attached to the run.
	Tags []string
}

// O11yBackend identifies an observability launcher integration.
//
// The empty value means the default backend, currently O11yGrafanaAgent.
type O11yBackend string

const (
	// O11yGrafanaAgent runs providers through grafana/agento11y.
	O11yGrafanaAgent O11yBackend = "grafana_agent"
)

// Message is input sent to a running provider.
//
// Send normalizes Text for the transport. For stdin-based providers this means
// writing a trailing newline when one is missing. More keeps input open for
// later Send calls; the zero value marks the message as the final input.
type Message struct {
	// Text is the user input to send to the active provider.
	Text string
	// More reports whether more input will be sent after this message.
	More bool
}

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

// Event is a raw event emitted by a Run.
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

// StreamEvent is the provider-neutral assistant stream view.
//
// Delta is the newly available assistant text. Text is the complete assistant
// message accumulated so far for the run. Providers without native streaming
// still produce StreamEvents, usually one event per stdout line or one final
// message, so callers can use the same API either way.
type StreamEvent struct {
	// ID identifies the logical assistant stream that produced the text.
	ID string
	// Text is the full assistant message accumulated so far.
	Text string
	// Delta is the newly available assistant text for this event.
	Delta string
}

// Result is the settled outcome of a run.
//
// Message is the provider-neutral assistant response assembled from Stream.
// Output and Stderr preserve the raw captured process streams. ExitCode is
// always populated once Wait returns, even when the returned error is non-nil.
type Result struct {
	// RunID is the a3-job-prefixed durable run identifier.
	RunID string
	// Provider is the provider used for the run.
	Provider Provider
	// Message is the provider-neutral assistant reply assembled from Stream.
	Message string
	// Output is the raw captured stdout, including line endings.
	Output string
	// Stderr is the raw captured stderr, including line endings.
	Stderr string
	// ExitCode is the process exit code, or -1 when no process code is available.
	ExitCode int
	// Conversation is the provider continuation state after the run.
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

// Response is the high-level reply returned by Ask and Wait.
type Response = Result

// Job is a running request returned by Start.
type Job = Run

// RunEvent is an event emitted during a run.
type RunEvent = Event

// RunResult is the final result delivered to a run handler.
type RunResult = Result

// RunHandler receives lifecycle callbacks for a3 runs. Implementations are
// best-effort consumers such as logging, metrics, or telemetry handlers.
type RunHandler interface {
	// RunStarted is called once when a run starts. The returned context is
	// passed to later callbacks for the same run.
	RunStarted(context.Context, RunInfo) context.Context
	// RunEvent is called for each lifecycle event emitted by the run.
	RunEvent(context.Context, RunEvent)
	// RunFinished is called once when the run has completed.
	RunFinished(context.Context, RunResult)
}

// Client starts and tracks coding-agent subprocesses.
//
// A Client is safe for concurrent use. It owns every Run it starts until the
// run finishes or the cleanup function returned by NewClient is called.
type Client struct {
	// StateDir stores run state for ListRuns and SignalRun. Empty uses the
	// default user state directory.
	StateDir string
	runner   processRunner
	handler  RunHandler

	// maxConcurrent caps how many provider subprocesses may run at once.
	// A value <= 0 means unlimited. sem is the counting semaphore enforcing
	// that cap; it is nil when the limit is unlimited.
	maxConcurrent int
	sem           chan struct{}

	mu      sync.Mutex
	tracked map[*Run]struct{}
	cleaned bool
}

// NewClient builds a Client and returns it alongside a cleanup function that
// tears down every subprocess the client started and is still tracking. The
// cleanup function is safe to call exactly once and is an idempotent no-op on
// any subsequent call.
func NewClient(opts ...Option) (*Client, func() error) {
	c := &Client{maxConcurrent: 3, tracked: make(map[*Run]struct{})}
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

// track registers a Run so the client owns its lifecycle until the Run
// finishes naturally or cleanup tears it down.
func (c *Client) track(run *Run) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tracked[run] = struct{}{}
}

// untrack removes a Run once it has finished on its own.
func (c *Client) untrack(run *Run) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.tracked, run)
}

// release frees one concurrency slot. It is paired 1:1 with the acquire in
// start and is a no-op when the limit is unlimited.
func (c *Client) release() {
	if c.sem != nil {
		<-c.sem
	}
}

// trackedCount reports how many Runs the client is still tracking.
func (c *Client) trackedCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.tracked)
}

// cleanup kills every still-tracked Run and stops tracking it. It is safe to
// call more than once; calls after the first are no-ops.
func (c *Client) cleanup() error {
	c.mu.Lock()
	if c.cleaned {
		c.mu.Unlock()
		return nil
	}
	c.cleaned = true
	runs := make([]*Run, 0, len(c.tracked))
	for run := range c.tracked {
		runs = append(runs, run)
	}
	c.tracked = make(map[*Run]struct{})
	c.mu.Unlock()

	for _, run := range runs {
		if err := run.Kill(context.Background()); err != nil {
			return err
		}
	}
	return nil
}

// Option customizes a Client built by NewClient.
type Option func(*Client)

// WithStateDir stores run state in dir instead of the default user state
// directory.
func WithStateDir(dir string) Option {
	return func(c *Client) { c.StateDir = dir }
}

// WithProcessRunner replaces subprocess startup. It is mainly for tests and
// alternate process supervisors inside this package.
func WithProcessRunner(r processRunner) Option {
	return func(c *Client) { c.runner = r }
}

// WithRunHandler registers a best-effort run lifecycle handler. The option is
// additive; pass it more than once to call multiple handlers for every run.
func WithRunHandler(handler RunHandler) Option {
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

// Ask runs one request to completion and returns the final response.
//
// Use Start when the caller needs streaming output, interactive input, or
// explicit stopping. Ask closes provider stdin after submitting the request.
func (c *Client) Ask(ctx context.Context, req Request) (Result, error) {
	run, err := c.Start(ctx, req)
	if err != nil {
		return Result{}, err
	}
	msg := Message{}
	if askUsesStdin(req) {
		msg.Text = req.Prompt
	}
	if err := run.Send(ctx, msg); err != nil {
		_ = run.Kill(context.Background())
		return Result{}, err
	}
	result, waitErr := run.Wait(ctx)
	return result, waitErr
}

func askUsesStdin(req Request) bool {
	return req.Provider == ProviderTestEcho && req.Prompt != "" && (req.TestEchoMode == "" || req.TestEchoMode == "echo")
}
