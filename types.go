package a3

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/grafana/a3/codex"
	"github.com/grafana/a3/pkg/proc"
)

// Provider names the coding-agent CLI integration a request should run.
//
// Production providers map to real executables such as claude, codex, or pi.
// TestEcho is reserved for tests and examples that need deterministic
// local process behavior.
type Provider string

const (
	// Claude runs the Claude CLI.
	Claude Provider = "claude"
	// Codex runs the Codex CLI.
	Codex Provider = "codex"
	// Gemini runs the Gemini CLI.
	Gemini Provider = "gemini"
	// Cursor runs the Cursor Agent CLI.
	Cursor Provider = "cursor"
	// Qwen runs the Qwen CLI.
	Qwen Provider = "qwen"
	// Opencode runs the OpenCode CLI.
	Opencode Provider = "opencode"
	// Pi runs Pi through its JSONL RPC transport.
	Pi Provider = "pi"
	// TestEcho runs the internal deterministic echo helper.
	TestEcho Provider = "testecho"
)

// Request describes one coding-agent conversation.
//
// A Request is a snapshot: Start, Ask, and task loading copy the slice values
// they need and do not observe later mutations. Instrumenter is retained as an
// interface value and must be safe for concurrent use. Prompt is the initial
// user message. ExtraArgs are native provider arguments and are passed after
// the arguments managed by a3.
type Request struct {
	// Name is an optional human-readable conversation name.
	Name string
	// Provider selects the coding-agent CLI to run.
	Provider Provider
	// Model selects the provider model. Empty uses the provider default.
	Model string
	// Codex configures the Codex provider. It is ignored by other providers.
	Codex codex.Options
	// Prompt is the initial user message.
	Prompt string
	// Workdir is the provider subprocess working directory. Empty means the
	// current working directory at start time.
	Workdir string
	// CommandPath overrides the provider executable path.
	CommandPath string
	// Continuation carries provider-specific continuation references.
	Continuation Continuation
	// ExtraArgs are provider-native arguments appended after a3-managed args.
	ExtraArgs []string
	// Env contains KEY=value additions for the provider subprocess environment.
	Env []string
	// OutputLogDir enables raw stdout/stderr capture into timestamped log files.
	OutputLogDir string
	// Instrumenter optionally prepares the process command immediately before
	// launch. It is separate from process lifecycle events and callbacks.
	Instrumenter Instrumenter
}

// Command is the exact process command passed to an Instrumenter immediately
// before A3 starts it.
type Command = proc.Command

// Instrumenter can prepare an A3 command immediately before launch.
// Implementations may wrap the command or add environment entries.
type Instrumenter interface {
	Instrument(context.Context, Command) (Command, error)
}

// EventType classifies raw provider lifecycle and stream events.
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

// Event is one raw provider activity payload.
//
// Stdout and Stderr events contain one decoded line of provider output in Data.
// EventExit is emitted after the provider subprocess has finished and buffers
// are settled.
// Hooks receives these values in LifecycleEvent.Activity.
type Event struct {
	// Type classifies the lifecycle or stream event.
	Type EventType
	// Time is when a3 emitted the event.
	Time time.Time
	// Data is event-specific text, such as a stdout line or exit summary.
	Data string
}

// StreamEvent is one ordered provider-neutral conversation stream event.
//
// Implementations are closed to this package. Callers consume concrete
// ConversationEvent, TextEvent, and ActivityEvent values with a type switch:
//
//	for event := range conversation.Stream(ctx) {
//		switch event := event.(type) {
//		case ConversationEvent:
//			// Observe the conversation lifecycle.
//		case TextEvent:
//			// Render event.Delta.
//		case ActivityEvent:
//			// Show provider-neutral work activity.
//		}
//	}
type StreamEvent interface {
	streamEvent()
}

// ConversationState describes the provider-neutral lifecycle state of a conversation.
type ConversationState string

const (
	// ConversationStateRunning means the provider conversation has started.
	ConversationStateRunning ConversationState = "running"
	// ConversationStateCompleted means the conversation settled successfully.
	ConversationStateCompleted ConversationState = "completed"
	// ConversationStateFailed means the conversation settled with an error.
	ConversationStateFailed ConversationState = "failed"
	// ConversationStateStopped means the conversation was deliberately stopped.
	ConversationStateStopped ConversationState = "stopped"
)

// Support describes the operations supported by one Conversation.
//
// Values are fixed when the conversation starts. Callers should treat the
// exported Conversation.Supports snapshot as read-only. Operation errors remain
// authoritative because conversation state can change after a capability check.
type Support struct {
	// Interrupt reports whether InterruptAgent can interrupt the active agent
	// through a provider-native protocol.
	Interrupt bool
	// Input reports whether Input can deliver caller writes to the conversation.
	Input bool
}

// ConversationEvent is one provider-neutral conversation lifecycle snapshot.
//
// ID and Provider remain stable for the conversation. PID and PGID are zero until a
// child starts. ExitCode is -1 until a process code is available. State is the
// authoritative outcome; ExitCode may be zero for a non-process failure or -1
// for a successful managed shutdown.
type ConversationEvent struct {
	// ID is the durable A3 conversation identifier.
	ID string
	// Provider is the provider used by the conversation.
	Provider Provider
	// Supports is the conversation capability snapshot.
	Supports Support
	// State is the lifecycle state represented by this snapshot.
	State ConversationState
	// PID is the provider process ID, or zero if no child started.
	PID int
	// PGID is the provider process group ID, or zero if no child started.
	PGID int
	// ExitCode is the process exit code, or -1 when unavailable.
	ExitCode int
	// Time is when the conversation entered State.
	Time time.Time
}

func (ConversationEvent) streamEvent() {}

// TextEvent is an incremental provider-neutral assistant text update.
//
// Delta is the newly available assistant text. Text is the complete assistant
// message accumulated so far for the conversation. Providers without native streaming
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

// Result is the settled outcome of a conversation.
//
// Message is the provider-neutral assistant response assembled from Stream.
// Output and Stderr preserve the raw captured subprocess streams. ExitCode is
// always populated once Wait returns, even when the returned error is non-nil.
type Result struct {
	// ID is the durable conversation identifier.
	//
	// Conversation IDs look like a3-conversation-YYYYMMDDTHHMMSS-xxxxxxxxxxxx, where the
	// timestamp is UTC and the suffix is 12 lowercase hex characters.
	ID string
	// Provider is the provider used for the conversation.
	Provider Provider
	// Message is the provider-neutral assistant reply assembled from Stream.
	Message string
	// Output is the raw captured stdout, including line endings.
	Output string
	// Stderr is the raw captured stderr, including line endings.
	Stderr string
	// ExitCode is the process exit code, or -1 when no process code is available.
	ExitCode int
	// Continuation is the provider continuation state after the conversation.
	Continuation Continuation
	// StartedAt is when the provider process started.
	StartedAt time.Time
	// FinishedAt is when the provider subprocess and stream capture finished.
	FinishedAt time.Time
	// Duration is the elapsed time between StartedAt and FinishedAt.
	Duration time.Duration
	// OutputLogPaths maps stream names such as stdout and stderr to raw log files.
	OutputLogPaths map[string]string
}

// ConversationInfo describes a conversation when it starts.
//
// It is delivered to Hooks in a LifecycleStarted event.
// A3 keeps this information in memory only; it does not write conversation
// records to disk.
type ConversationInfo struct {
	// ID identifies the live conversation.
	ID string
	// Name is the optional human-readable conversation name supplied in Request.
	Name string
	// Provider is the provider used by the conversation.
	Provider Provider
	// ModelName is the explicitly selected provider model when known.
	ModelName string
	// Prompt is the initial user prompt.
	Prompt string
	// Workdir is the provider process working directory.
	Workdir string
	// OutputLogDir is the configured raw-output logging directory.
	OutputLogDir string
	// CommandPath is the executable path used for the provider process.
	CommandPath string
	// CommandArgCount is the number of provider arguments.
	CommandArgCount int
	// StartedAt is when the provider process started.
	StartedAt time.Time
	// UpdatedAt is the time this snapshot was created.
	UpdatedAt time.Time
	// PID is the provider process ID.
	PID int
	// PGID is the provider process group ID.
	PGID int
	// Status is the lifecycle status at the time of this snapshot.
	Status string
	// Continuation is the provider continuation state at start.
	Continuation Continuation
}

// Lifecycle identifies one stage of a passive conversation
// lifecycle callback.
type Lifecycle string

const (
	// LifecycleStarted is delivered once after a conversation starts.
	LifecycleStarted Lifecycle = "started"
	// LifecycleActivity is delivered for each raw provider activity.
	LifecycleActivity Lifecycle = "activity"
	// LifecycleFinished is delivered once after a conversation finishes.
	LifecycleFinished Lifecycle = "finished"
)

// LifecycleEvent is one passive conversation lifecycle notification.
//
// Exactly one payload matches Kind: Started, Activity, or Finished.
type LifecycleEvent struct {
	Kind     Lifecycle
	Started  ConversationInfo
	Activity Event
	Finished Result
}

// Hooks receives conversation lifecycle events without owning or
// controlling the conversation. Hooks are best-effort consumers such as
// logging, metrics, or telemetry callbacks.
//
// A3 passes the context returned from each callback to that same callback for
// the next event in the conversation. Returning nil keeps the incoming context.
type Hooks func(context.Context, LifecycleEvent) context.Context

var (
	// ErrClientClosed is returned when a conversation is started after the client is
	// closed.
	ErrClientClosed = errors.New("a3: client closed")
	// ErrStopped reports a conversation deliberately stopped by its owner, distinct
	// from a provider or protocol failure.
	ErrStopped = errors.New("a3: process stopped")
	// ErrInterruptUnsupported reports that a conversation has no provider-native
	// agent interruption mechanism.
	ErrInterruptUnsupported = errors.New("a3: agent interrupt unsupported")
	// ErrInterruptUnavailable reports that a supported conversation has no running
	// agent to interrupt yet.
	ErrInterruptUnavailable = errors.New("a3: agent interrupt unavailable")
)

// Client starts and tracks coding-agent subprocesses.
//
// A Client is safe for concurrent use. It owns every Conversation it starts
// until the conversation finishes or Close is called.
type Client struct {
	runner processRunner
	hooks  []Hooks

	mu      sync.Mutex
	tracked map[*Conversation]struct{}
	cleaned bool
}

// New returns a client with the supplied options. Call Close on the returned
// client when it is no longer needed to stop and release owned conversations.
func New(opts ...Option) *Client {
	c := &Client{
		tracked: make(map[*Conversation]struct{}),
	}
	for _, opt := range opts {
		opt(c)
	}
	if c.runner == nil {
		c.runner = osProcessRunner{}
	}
	return c
}

// Close stops every conversation the client still owns and permanently closes the
// client. It is safe to call more than once.
func (c *Client) Close() error {
	return c.cleanup()
}

// trackedCount reports how many conversations the client is still tracking.
func (c *Client) trackedCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.tracked)
}

// cleanup stops every still-tracked Conversation and stops tracking it. It is safe to
// call more than once; calls after the first are no-ops.
func (c *Client) cleanup() error {
	c.mu.Lock()
	if c.cleaned {
		c.mu.Unlock()
		return nil
	}
	c.cleaned = true
	processes := make([]*Conversation, 0, len(c.tracked))
	for process := range c.tracked {
		processes = append(processes, process)
	}
	c.mu.Unlock()

	var cleanupErr error
	for _, process := range processes {
		if err := process.Stop(context.Background(), true); err != nil {
			cleanupErr = errors.Join(cleanupErr, err)
		}
	}
	return cleanupErr
}

// Option customizes a Client built by New.
type Option func(*Client)

func withProcessRunner(r processRunner) Option {
	return func(c *Client) { c.runner = r }
}

// WithHooks registers a passive, best-effort conversation lifecycle callback.
// The option is additive; pass it more than once to call multiple hooks for
// every conversation.
func WithHooks(hooks Hooks) Option {
	return func(c *Client) {
		if hooks != nil {
			c.hooks = append(c.hooks, hooks)
		}
	}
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
			_ = process.Stop(context.Background(), true)
			return Result{}, err
		}
	}
	if err := input.Close(); err != nil {
		_ = process.Stop(context.Background(), true)
		return Result{}, err
	}
	result, waitErr := process.Wait(ctx)
	return result, waitErr
}

func askUsesStdin(req Request) bool {
	return req.Provider == TestEcho && req.Prompt != "" && (len(req.ExtraArgs) == 0 || req.ExtraArgs[0] == "echo")
}
