package a3

import (
	"context"
	"errors"
	"sync"
	"time"
)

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

	// Sigil runs the provider CLI under the sigil launcher
	// (github.com/grafana/sigil-sdk) so the session is captured by Grafana AI
	// Observability. Only providers the sigil launcher knows how to launch can
	// be wrapped.
	Sigil bool
	// SigilTags are key=value tags forwarded to the sigil launcher as repeated
	// --tag flags so every captured generation carries them for filtering.
	// They require Sigil to be set.
	SigilTags []string

	// TestEchoMode selects the internal test echo behavior. It is ignored by
	// production providers.
	TestEchoMode string
}

type Message struct {
	Text string
}

type EventType string

const (
	EventStarted EventType = "started"
	EventStdout  EventType = "stdout"
	EventStderr  EventType = "stderr"
	EventExit    EventType = "exit"
)

type Event struct {
	Type EventType
	Time time.Time
	Data string
}

type Result struct {
	RunID          string
	Provider       Provider
	Output         string
	Stderr         string
	ExitCode       int
	Conversation   ConversationID
	StartedAt      time.Time
	FinishedAt     time.Time
	Duration       time.Duration
	OutputLogPaths map[string]string
}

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
