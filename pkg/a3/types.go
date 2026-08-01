package a3

import (
	"context"
	"errors"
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
	ProviderClaude   Provider = "claude"
	ProviderCodex    Provider = "codex"
	ProviderGemini   Provider = "gemini"
	ProviderQwen     Provider = "qwen"
	ProviderOpencode Provider = "opencode"
	ProviderPi       Provider = "pi"
	ProviderTestEcho Provider = "testecho"
)

// Request describes one coding-agent run.
//
// A Request is a snapshot: Start, Ask, Pool, and task loading copy the values
// they need and do not observe later mutations. Prompt is the initial user
// message. ExtraArgs are native provider arguments and are passed after the
// arguments managed by a3.
type Request struct {
	Provider Provider
	Prompt   string
	Workdir  string
	// CommandPath overrides the provider executable path.
	CommandPath  string
	Conversation ConversationID
	ExtraArgs    []string
	Env          []string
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
	Enabled bool
	Backend O11yBackend
	Tags    []string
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
// writing a trailing newline when one is missing.
type Message struct {
	Text string
}

// EventType classifies raw process lifecycle and stream events.
type EventType string

const (
	EventStarted EventType = "started"
	EventStdout  EventType = "stdout"
	EventStderr  EventType = "stderr"
	EventExit    EventType = "exit"
)

// Event is a raw event emitted by a Run.
//
// Stdout and Stderr events contain one decoded line of provider output in Data.
// EventExit is emitted after the process has finished and buffers are settled.
type Event struct {
	Type EventType
	Time time.Time
	Data string
}

// StreamEvent is the provider-neutral assistant stream view.
//
// Delta is the newly available assistant text. Text is the complete assistant
// message accumulated so far for the run. Providers without native streaming
// still produce StreamEvents, usually one event per stdout line or one final
// message, so callers can use the same API either way.
type StreamEvent struct {
	ID    string
	Text  string
	Delta string
}

// Result is the settled outcome of a run.
//
// Message is the provider-neutral assistant response assembled from Stream.
// Output and Stderr preserve the raw captured process streams. ExitCode is
// always populated once Wait returns, even when the returned error is non-nil.
type Result struct {
	RunID          string
	Provider       Provider
	Message        string
	Output         string
	Stderr         string
	ExitCode       int
	Conversation   ConversationID
	StartedAt      time.Time
	FinishedAt     time.Time
	Duration       time.Duration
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

func WithStateDir(dir string) Option {
	return func(c *Client) { c.StateDir = dir }
}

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

func (c *Client) Ask(ctx context.Context, req Request) (Result, error) {
	run, err := c.Start(ctx, req)
	if err != nil {
		return Result{}, err
	}
	if askUsesStdin(req) {
		if err := run.Send(ctx, Message{Text: req.Prompt}); err != nil {
			_ = run.Kill(context.Background())
			return Result{}, err
		}
	}
	closeErr := run.closeInput()
	result, waitErr := run.Wait(ctx)
	return result, errors.Join(closeErr, waitErr)
}

func askUsesStdin(req Request) bool {
	return req.Provider == ProviderTestEcho && req.Prompt != "" && (req.TestEchoMode == "" || req.TestEchoMode == "echo")
}
