package a3

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/grafana/a3/internal/providers"
	"github.com/grafana/a3/pkg/codex"
)

// Provider names the CLI-backed agent integration a request should run.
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
	// GrafanaAssistant runs Grafana Assistant through gcx.
	GrafanaAssistant Provider = "grafana-assistant"
	// TestEcho runs the internal deterministic echo helper.
	TestEcho Provider = "testecho"
)

// PermissionAutoreply controls whether a3 automatically answers typed
// provider permission interactions for one request.
type PermissionAutoreply string

const (
	// PermissionAutoreplyOff leaves permission interactions with the ordinary
	// interaction handler or stream owner. The empty value has the same effect.
	PermissionAutoreplyOff PermissionAutoreply = "off"
	// PermissionAutoreplyDeny selects one ephemeral denial when available.
	PermissionAutoreplyDeny PermissionAutoreply = "deny"
	// PermissionAutoreplyApprove selects the narrowest ephemeral approval when
	// exactly one safe choice is available.
	PermissionAutoreplyApprove PermissionAutoreply = "approve"
)

// Request describes one agent conversation.
//
// A Request is a snapshot: Start and Ask copy the slice values they need and
// do not observe later mutations. Prompt is the initial user message. ExtraArgs
// are native provider arguments and are passed after the arguments managed by a3.
type Request struct {
	// Name is an optional human-readable conversation name.
	Name string
	// Provider selects the CLI-backed agent integration to run.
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
	// Continuation is the selected provider's native session or thread ID.
	Continuation Continuation
	// ExtraArgs are provider-native arguments appended after a3-managed args.
	ExtraArgs []string
	// Env contains KEY=value additions for the provider subprocess environment.
	Env []string
	// Tags are provider-neutral labels for this conversation. Hooks may use them
	// as telemetry dimensions. They are copied when the conversation starts.
	Tags map[string]string
	// InteractionHandler handles provider-initiated interactions for this
	// request. When non-nil, it overrides the client's default handler.
	InteractionHandler InteractionHandler
	// PermissionAutoreply optionally answers typed permission interactions for
	// this request. It never answers questions or persists provider grants.
	PermissionAutoreply PermissionAutoreply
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
// Hook receives these values in LifecycleEvent.Activity.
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
// ConversationEvent, ContinuationEvent, ThreadEvent, TextEvent, ActivityEvent,
// and InteractionEvent values with a type switch:
//
//	for event := range conversation.Stream(ctx) {
//		switch event := event.(type) {
//		case ConversationEvent:
//			// Observe the conversation lifecycle.
//		case ContinuationEvent:
//			// Persist the provider-native session or thread ID.
//		case ThreadEvent:
//			// Update a child thread in the conversation.
//		case TextEvent:
//			// Render event.Delta.
//		case ActivityEvent:
//			// Show provider-neutral work activity.
//		case InteractionEvent:
//			// Ask the user, then call conversation.InteractionReply.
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

// Capabilities describes the operations supported by one Conversation.
//
// Values are fixed when the conversation starts. Callers should treat the
// exported Conversation.Capabilities snapshot as read-only. Operation errors remain
// authoritative because conversation state can change after a capability check.
type Capabilities struct {
	// Interrupt reports whether InterruptAgent can interrupt the active agent
	// through a provider-native protocol.
	Interrupt bool
	// FollowUp reports whether Input can deliver additional user messages to this
	// already-running conversation. It does not describe the initial Request.Prompt.
	FollowUp bool
	// Interactions reports whether structured provider-initiated interactions are
	// supported.
	Interactions bool
	// PermissionInteractions reports whether permission interactions include
	// machine-readable effects that a3 can safely answer automatically.
	PermissionInteractions bool
}

// ConversationEvent is one provider-neutral conversation lifecycle snapshot.
//
// ID and Provider remain stable for the conversation. PID and PGID are zero until a
// child starts. ExitCode is -1 until a process code is available. State is the
// authoritative outcome; ExitCode may be zero for a non-process failure or -1
// for a successful managed shutdown.
type ConversationEvent struct {
	// ID is the durable a3 conversation identifier.
	ID string
	// Provider is the provider used by the conversation.
	Provider Provider
	// Capabilities is the conversation capability snapshot.
	Capabilities Capabilities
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
	// ThreadID identifies the thread that produced the text. Use
	// Conversation.IsRootThread to determine whether it is the root thread.
	ThreadID ThreadID
	// Text is the full assistant message accumulated so far.
	Text string
	// Delta is the newly available assistant text for this event.
	Delta string
}

func (TextEvent) streamEvent() {}

// ContinuationEvent reports the provider-native continuation ID as soon as it
// becomes known. A conversation emits at most one ContinuationEvent. The event
// is retained in Stream's replay journal, so late subscribers receive it too.
//
// For resumed sessions, Request.Continuation is already known and is emitted
// promptly after the running lifecycle event. For new sessions, provider timing
// determines where this event appears relative to text and activities.
type ContinuationEvent struct {
	// Continuation is the selected provider's native session or thread ID.
	Continuation Continuation
}

func (ContinuationEvent) streamEvent() {}

// ThreadID identifies a provider child thread within one conversation.
//
// It is distinct from Continuation: a continuation resumes the root provider
// conversation, while a ThreadID attributes work within that conversation.
// An empty ThreadID always means the root conversation.
type ThreadID string

// Status describes the lifecycle state of a child thread, activity, or
// interaction.
type Status string

const (
	// StatusRunning means the thread, activity, or interaction is active.
	StatusRunning Status = "running"
	// StatusCompleted means the thread, activity, or interaction settled successfully.
	StatusCompleted Status = "completed"
	// StatusFailed means the thread, activity, or interaction settled with an error.
	StatusFailed Status = "failed"
	// StatusStopped means the thread, activity, or interaction was stopped,
	// canceled, or expired.
	StatusStopped Status = "stopped"
)

// InteractionKind classifies a provider prompt without exposing its native
// payload.
type InteractionKind string

const (
	// InteractionKindPermission asks the caller to approve or deny an action.
	InteractionKindPermission InteractionKind = "permission"
	// InteractionKindSelection asks the caller to select from structured choices.
	InteractionKindSelection InteractionKind = "selection"
	// InteractionKindText asks the caller for free-form text.
	InteractionKindText InteractionKind = "text"
	// InteractionKindEditor asks the caller for text using an editor-like input.
	InteractionKindEditor InteractionKind = "editor"
)

// InteractionEvent represents one provider-initiated prompt in the
// conversation stream. Choices and AllowText are independent, and Multiple
// applies only to selected choice IDs.
type InteractionEvent struct {
	// ID identifies this prompt and correlates a later call to
	// Conversation.InteractionReply.
	ID string
	// ThreadID identifies the thread to which this interaction belongs.
	ThreadID string
	// Kind classifies the requested permission, selection, text, or editor
	// interaction.
	Kind InteractionKind
	// Status reports whether the prompt is waiting, completed, stopped, or failed.
	Status Status
	// Title is a compact human-readable heading for the prompt.
	Title string
	// Prompt is the provider's question or requested decision.
	Prompt string
	// Choices contains the structured choices offered by the provider.
	Choices []InteractionChoice
	// AllowText reports whether the interaction accepts a free-text response.
	AllowText bool
	// Multiple reports whether more than one choice may be selected. It does not
	// control text.
	Multiple bool
	// Secret prevents response material from entering streams, replay, hooks,
	// logs, or errors.
	Secret bool
	// Response records a safe terminal decision. It is nil while running and
	// never reveals secret answers.
	Response *InteractionResponse
}

func (InteractionEvent) streamEvent() {}

// InteractionChoice is one selectable answer offered by a provider prompt.
type InteractionChoice struct {
	// ID is the stable value returned in InteractionResponse.ChoiceIDs when
	// selected.
	ID string
	// Label is the concise choice text shown to the user.
	Label string
	// Description provides optional context about the choice and its effect.
	Description string
	// PermissionEffect is the machine-readable authorization effect of this
	// choice. It is empty for non-permission and unclassified choices.
	PermissionEffect PermissionEffect
}

// PermissionEffect describes the scope and lifetime of one permission choice.
type PermissionEffect string

const (
	// PermissionEffectAllowOnce allows one operation.
	PermissionEffectAllowOnce PermissionEffect = "allow_once"
	// PermissionEffectAllowTurn allows operations during the current agent turn.
	PermissionEffectAllowTurn PermissionEffect = "allow_turn"
	// PermissionEffectAllowSession allows operations during the provider session.
	PermissionEffectAllowSession PermissionEffect = "allow_session"
	// PermissionEffectAllowAlways records a persistent approval.
	PermissionEffectAllowAlways PermissionEffect = "allow_always"
	// PermissionEffectDenyOnce denies one operation.
	PermissionEffectDenyOnce PermissionEffect = "deny_once"
	// PermissionEffectDenyAlways records a persistent denial.
	PermissionEffectDenyAlways PermissionEffect = "deny_always"
)

// InteractionResponse is the caller's answer to one running interaction. Text
// and ChoiceIDs are mutually exclusive, and a response without either must set
// Cancel.
type InteractionResponse struct {
	// ChoiceIDs contains selected choice IDs, with at most one unless Multiple is
	// true.
	ChoiceIDs []string
	// Text is the free-text answer. Secret text is delivered only to the provider.
	Text string
	// Cancel requests cancellation instead of answering or selecting a choice.
	Cancel bool
}

// InteractionHandler answers a provider prompt while ordered public stream
// delivery is paused. Provider protocol reading and buffering continue while
// the handler runs. If the handler returns an error, a3 ignores its response,
// sends a safe provider-appropriate cancellation, decline, or error, and emits
// a failed interaction without exposing handler or response details. Secret
// response material is sent only to the provider and is never copied into
// streams, replay, hooks, logs, or errors. The provider decides whether it
// continues or terminates after the response.
type InteractionHandler func(context.Context, InteractionEvent) (InteractionResponse, error)

// ThreadEvent is one provider-neutral child-thread lifecycle snapshot.
//
// Providers reuse ID as a child thread moves through its lifecycle. ParentID
// is empty for a direct child of the root conversation. Conversation content is
// not duplicated here; TextEvent and ActivityEvent use ThreadID to attribute it.
type ThreadEvent struct {
	// ID identifies the child thread within this conversation.
	ID ThreadID
	// ParentID identifies the parent child thread. It is empty when the parent is
	// the root conversation.
	ParentID ThreadID
	// Status is the child thread lifecycle state represented by this snapshot.
	Status Status
}

func (ThreadEvent) streamEvent() {}

// ActivityKind classifies provider-neutral agent work.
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

// ActivityEvent is one provider-neutral agent activity update.
//
// Providers reuse ID as an activity moves from running to a terminal status.
// TextOffset is the Unicode rune offset after assistant text emitted before the
// update, allowing a UI to position activity among streamed text.
type ActivityEvent struct {
	// MCP identifies the MCP tool and server when the provider supplies them.
	MCP *MCPCall
	ID  string
	// ThreadID identifies the thread that produced the activity. Use
	// Conversation.IsRootThread to determine whether it is the root thread.
	ThreadID   ThreadID
	Kind       ActivityKind
	Status     Status
	Label      string
	Detail     string
	TextOffset int
	Time       time.Time
}

func (ActivityEvent) streamEvent() {}

// MCPCall describes the tool and server behind an MCP activity.
type MCPCall = providers.MCPCall

// Result is the settled outcome of a conversation.
//
// Message is the provider-neutral assistant response assembled from Stream.
// Output and Stderr preserve the raw captured subprocess streams. ExitCode and
// ExitOK are always populated once Wait returns, even when the returned error is
// non-nil.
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
	// ExitOK reports whether the conversation settled without an unexpected
	// process, protocol, or stream-capture failure. It can be true with a nonzero
	// ExitCode when a3 intentionally stopped a completed long-lived provider.
	ExitOK bool
	// Continuation is the provider's latest native session or thread ID.
	Continuation Continuation
	// StartedAt is when the provider process started.
	StartedAt time.Time
	// FinishedAt is when the provider subprocess and stream capture finished.
	FinishedAt time.Time
	// Duration is the elapsed time between StartedAt and FinishedAt.
	Duration time.Duration
}

// ConversationInfo describes a conversation when it starts.
//
// It is delivered to Hook in a LifecycleStarted event.
type ConversationInfo struct {
	// ID identifies the live conversation.
	ID string
	// Name is the optional conversation name supplied in Request.
	Name string
	// Provider is the provider used by the conversation.
	Provider Provider
	// ModelName is the explicitly selected provider model when known.
	ModelName string
	// Prompt is the initial user prompt.
	Prompt string
	// Workdir is the provider process working directory.
	Workdir string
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
	// Continuation is the provider-native ID known when the conversation starts.
	Continuation Continuation
	// Tags are the provider-neutral labels supplied in Request. Hooks must treat
	// this snapshot as read-only.
	Tags map[string]string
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

// Hook receives conversation lifecycle events without owning or
// controlling the conversation. A Hook is a best-effort consumer such as a
// logging, metrics, or telemetry callbacks.
//
// a3 passes the context returned from each callback to that same callback for
// the next event in the conversation. Returning nil keeps the incoming context.
type Hook func(context.Context, LifecycleEvent) context.Context

var (
	// ErrClientClosed is returned when a conversation is started after the client is
	// closed.
	ErrClientClosed = errors.New("a3: client closed")
	// ErrStopped reports a conversation deliberately stopped by its owner, distinct
	// from a provider or protocol failure.
	ErrStopped = errors.New("a3: process stopped")
	// ErrFollowUpUnsupported reports that a conversation cannot accept additional
	// user messages through Input.
	ErrFollowUpUnsupported = errors.New("a3: conversation follow-up unsupported")
	// ErrInterruptUnsupported reports that a conversation has no provider-native
	// agent interruption mechanism.
	ErrInterruptUnsupported = errors.New("a3: agent interrupt unsupported")
	// ErrInterruptUnavailable reports that a supported conversation has no running
	// agent to interrupt yet.
	ErrInterruptUnavailable = errors.New("a3: agent interrupt unavailable")
)

// Client starts and tracks agent subprocesses.
//
// A Client is safe for concurrent use. It owns every Conversation it starts
// until the conversation finishes or Close is called.
type Client struct {
	runner             processRunner
	hooks              []Hook
	interactionHandler InteractionHandler

	mu      sync.Mutex
	tracked map[*Conversation]struct{}
	cleaned bool
}

// New returns a client with the supplied options. Call Close on the returned
// client when it is no longer needed to stop and release owned conversations.
//
// Available options:
//
//   - [WithHook] adds a passive lifecycle callback for every conversation.
//   - [WithInteractionHandler] configures the default interaction handler.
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

// WithHook registers a passive, best-effort conversation lifecycle callback.
// The option is additive; pass it more than once to call multiple hooks for
// every conversation.
func WithHook(hook Hook) Option {
	return func(c *Client) {
		if hook != nil {
			c.hooks = append(c.hooks, hook)
		}
	}
}

// WithInteractionHandler configures the default provider-initiated interaction
// handler for every conversation started by the client. A non-nil
// Request.InteractionHandler overrides it.
func WithInteractionHandler(handler InteractionHandler) Option {
	return func(c *Client) {
		c.interactionHandler = handler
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
