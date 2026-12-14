package a3

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	providercursorsdk "github.com/grafana/a3/internal/providers/cursorsdk"
	"github.com/grafana/a3/pkg/claude"
	"github.com/grafana/a3/pkg/codex"
	"github.com/grafana/a3/pkg/cursorsdk"
	"github.com/grafana/a3/pkg/opencode"
	"github.com/grafana/a3/pkg/pi"
	"github.com/grafana/a3/pkg/proc"

	"github.com/grafana/a3/internal/providers"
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
	// Antigravity runs Google's Antigravity CLI (agy) as an Agent Client
	// Protocol agent.
	Antigravity Provider = "antigravity"
	// CursorSDK runs Cursor's local agent through the official @cursor/sdk
	// package, in a Node worker that a3 starts for each conversation.
	// Request.CommandPath is the Node executable and Request.CursorSDK
	// configures it.
	CursorSDK Provider = "cursor-sdk"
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
	// Goal requests a provider-native goal operation. Set starts work; get,
	// pause and clear are control-only and require Continuation. Resume starts
	// another native Codex turn. See GoalAction for provider support.
	Goal *GoalAction
	// InitialGoal is a caller-supplied tracking seed for a resumed Claude
	// session. It is not sent to Claude or emitted as authoritative state.
	// Native acknowledgements replace it. Other providers reject it.
	InitialGoal *Goal

	// EventHistoryLimit bounds retained stream events. Zero retains all events.
	// Subscribers that fall behind receive ReplayGapEvent before available history.
	EventHistoryLimit int
	// SingleConsumerStream releases events after delivery to a sole StreamDeltas
	// subscriber. Compaction pauses while multiple subscribers are active.
	// Later subscribers receive ReplayGapEvent for already consumed history.
	// Leave EventHistoryLimit zero to retain all undelivered events.
	SingleConsumerStream bool
	// GroupQuestions requests a single interaction for native question groups.
	// The default preserves individual Codex selection and text interactions.
	GroupQuestions bool
	// Name is an optional human-readable conversation name.
	Name string
	// Provider selects the CLI-backed agent integration to run.
	Provider Provider
	// Model selects the provider model. Empty uses the provider default.
	Model string
	// Codex configures the Codex provider. It is ignored by other providers.
	Codex codex.Options
	// Claude configures the Claude Code provider. It is ignored by other
	// providers.
	Claude claude.Options
	// CursorSDK configures the CursorSDK provider. It is ignored by other
	// providers.
	CursorSDK cursorsdk.Options
	// Pi configures the Pi provider. It is ignored by other providers.
	Pi pi.Options
	// OpenCode configures the OpenCode provider. It is ignored by other
	// providers.
	OpenCode opencode.Options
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
	// MCPServers are HTTP or stdio MCP servers added to the provider session
	// through its protocol, so their headers never reach argv or the
	// environment. ACP providers and Cursor SDK accept them; Start rejects them for other
	// providers.
	MCPServers []MCPServer
	// SessionMode is the ACP session mode ID, such as "auto", selected before
	// the first prompt. Only ACP providers accept it, and the conversation
	// fails when the agent does not offer the mode. Empty keeps the agent's
	// current mode.
	SessionMode string
	// ThoughtLevel is the value of the ACP session option of category
	// thought_level, such as "high", selected after the model, because the
	// levels an agent offers depend on its model. Only ACP providers accept
	// it, and the conversation fails when the model does not offer the level;
	// OpenCode, whose levels differ by model, keeps the model's own level
	// instead. Empty keeps the agent's current level.
	ThoughtLevel string
	// SystemPromptAppend is appended to the agent's own system prompt through
	// the session/new or session/load request, so it never reaches argv or
	// the conversation. Only Antigravity accepts it, and the conversation
	// fails when the agent does not advertise the extension.
	SystemPromptAppend string
	// AdditionalDirectories are absolute folders that an ACP session adds to
	// its workspace roots, through additionalDirectories in session/new and
	// session/load. Only ACP providers accept them, and an agent that does
	// not advertise sessionCapabilities.additionalDirectories does not get
	// them. What the agent allows in a root, such as edits, is its own policy.
	AdditionalDirectories []string
	// Images are sent with Prompt as native image input, after its text.
	// Claude reads them inline, Codex by path, and an ACP agent inline when
	// it advertises image prompts; the conversation fails when it does not.
	// Start rejects them for the other providers and without a Prompt.
	Images []Image
	// Attachments are non-image files sent with Prompt to ACP agents whose
	// prompt capabilities accept them (native audio, PDF resource links, or
	// embedded text resources). Files outside an agent's capabilities or size
	// budget stay path-only in Prompt.
	Attachments []Attachment
	// FollowSubagents reports the subagents of an ACP agent that keeps them
	// outside ACP as child threads: ThreadEvent snapshots, and TextEvent and
	// ActivityEvent with their ThreadID. OpenCode's come from the events of
	// the server that `opencode acp` starts, which a3 then starts on loopback
	// with a password made for the run. Antigravity's come from the files that
	// agy writes for each child conversation under its app data folder. Only
	// OpenCode and Antigravity accept it. A follow that fails leaves the
	// subagents out of the stream and adds one line to Result.Stderr; the turn
	// goes on.
	FollowSubagents bool
	// OnStdoutLine is called sequentially for each captured stdout line before
	// it is discarded or buffered. Callers that parse usage, marks, or traces
	// incrementally can pair this with DiscardOutput to avoid retaining raw
	// JSONL stdout in memory.
	OnStdoutLine func(line string) `json:"-"`
	// DiscardOutput skips buffering raw stdout into Result.Output.
	DiscardOutput bool

	// describe ends an ACP conversation once its session is described. Only
	// DescribeSession sets it.
	//
	describe bool
	// signInMethod makes an ACP conversation sign the agent in with this
	// method and end. Only SignIn sets it.
	//
	signInMethod string
	// signOut makes an ACP conversation sign the agent out and end. Only
	// SignOut sets it.
	//
	signOut bool
	// cursorSDKLogin makes a CursorSDK conversation sign the user in, and
	// cursorSDKLoginURL hears the sign-in page. Only SignIn sets
	// them.
	//
	cursorSDKLogin    *providercursorsdk.Login
	cursorSDKLoginURL func(string)
	// openCodeServer is the OpenCode server that a rewind and a subagent
	// follow use. Only Start sets it, for OpenCode.RewindAfterMessage and
	// FollowSubagents.
	//
	openCodeServer *openCodeServer
}

// MCPServer is one MCP server for a provider session: a streamable HTTP
// server at URL, or a stdio server that the agent starts with Command.
type MCPServer struct {
	// Name is the server name the provider shows and prefixes tool names with.
	Name string
	// URL is the streamable HTTP endpoint. It is empty for a stdio server.
	URL string
	// Command, Args and Env start a stdio server. Command is empty for an
	// HTTP server.
	Command string
	Args    []string
	Env     map[string]string
	// Headers are sent with every request to the server, for example
	// Authorization.
	Headers map[string]string
	// PreapprovedTools names tools of this server that run without a
	// permission prompt. a3 approves the agent's prompt for one of them once,
	// so it reaches neither the interaction handler nor the stream. Only
	// Antigravity, Cursor and CursorSDK accept it, for an HTTP server; the other ACP providers
	// take a native setting. CursorSDK cannot ask before an MCP call, so its
	// worker offers these tools as the SDK's custom tools, which run without
	// approval also in the sandbox, and offers none of the server's other
	// tools.
	PreapprovedTools []string
}

// Image is one image file for Request.Images.
type Image struct {
	// Path is the absolute path of the file.
	Path string
	// MediaType is its image/* type, such as image/png.
	MediaType string
}

// Attachment is one non-image file for Request.Attachments.
type Attachment struct {
	// Path is the absolute path of the file.
	Path string
	// Name is the user-visible file name.
	Name string
	// MediaType is its base MIME type, such as audio/mpeg or application/pdf.
	MediaType string
	// PathOnly keeps the file out of inline or embedded prompt blocks, such as
	// folded pasted text that agents inspect selectively.
	PathOnly bool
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

// TextEndEvent ends the assistant message ID while the turn goes on: the
// provider marked it as mid-turn commentary, so more work follows. Text that
// comes later belongs to a new message. Codex reports it.
type TextEndEvent struct {
	ID       string
	ThreadID ThreadID
}

func (TextEndEvent) streamEvent() {}

// ReasoningEvent streams the model's thinking or its reasoning summary, apart
// from the assistant text. Consecutive deltas with the same ID belong to one
// block.
type ReasoningEvent struct {
	ID       string   `json:"id"`
	ThreadID ThreadID `json:"threadId"`
	Delta    string   `json:"delta"`
}

func (ReasoningEvent) streamEvent() {}

// ContextUsageEvent reports how full the model's context window is. Claude
// Code reports it when a turn ends, Codex and ACP agents after each model
// call, and Pi after each model call and when a turn ends.
type ContextUsageEvent struct {
	ThreadID ThreadID `json:"threadId"`
	// Used is the number of tokens in the context window.
	Used int `json:"used"`
	// Input is the prompt size of the latest model call, when the provider
	// reports it apart from Used. Zero when unknown.
	Input int `json:"input"`
	// Limit is the size of the model's context window. Zero when the event
	// does not report it.
	Limit int `json:"limit"`
	// Categories split Used by source, when the provider reports them, as
	// Claude Code's /context does.
	Categories []ContextCategory `json:"categories"`
	// PromptCacheTTL is how long the provider keeps the prompt cache that
	// the turn's last request wrote: one hour or five minutes for Claude,
	// by how Claude Code signs in. Zero when unknown, as after a request
	// that the cache served whole.
	PromptCacheTTL time.Duration `json:"promptCacheTTL"`
}

// ContextCategory is one provider-reported part of a context window.
type ContextCategory struct {

	// ID is the provider's own category ID, such as Claude Code's
	// "system_tools".
	ID     string `json:"id"`
	Tokens int    `json:"tokens"`
}

func (ContextUsageEvent) streamEvent() {}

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
	// Questions are the questions of an InteractionKindQuestion prompt.
	Questions []InteractionQuestion
	// Plan is the plan of a prompt that asks to carry it out, such as Claude
	// Code's ExitPlanMode, whatever its length: Prompt may hold the tool's
	// input only up to a bound.
	Plan string
	// Command is the shell command of a prompt that runs one, such as Claude
	// Code's Bash, whatever the prompt's Title. Prompt holds the same command.
	Command string
	// Feedback reports a permission prompt whose deny choice takes
	// InteractionResponse.Feedback, which the agent reads with the denial.
	Feedback bool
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
	// Answers answers each question of an InteractionKindQuestion prompt, by
	// InteractionQuestion.ID. Such a prompt takes neither Text nor ChoiceIDs.
	Answers map[string]QuestionAnswer
	// Feedback is the user's reason with a deny choice, for a prompt with
	// InteractionEvent.Feedback.
	Feedback string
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
	// Title names the child thread for the user, such as a subagent's task.
	// It is empty when the provider names none, and a later snapshot without
	// one keeps the earlier title.
	Title string
	// Prompt is the task the parent gave the child thread, when the provider
	// reports it. A later snapshot without one keeps the earlier prompt.
	Prompt string
	// Progress is what a running child thread does now, such as its latest
	// step, when the provider reports it. A later running snapshot without
	// one keeps the earlier progress; a snapshot that ends the thread has
	// none.
	Progress string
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
	// ActivityKindTasks is the agent's task list: Detail is a JSON array of
	// {text, status} steps, with status pending, running or completed.
	ActivityKindTasks ActivityKind = providers.TaskListKind
	// ActivityKindImageGeneration is an image the agent made: Label is the
	// file it saved, empty until it has one, and Detail the prompt it drew.
	ActivityKindImageGeneration ActivityKind = "image-generation"
)

// ActivityEvent is one provider-neutral agent activity update.
//
// Providers reuse ID as an activity moves from running to a terminal status.
// TextOffset is the Unicode rune offset after assistant text emitted before the
// update, allowing a UI to position activity among streamed text.
type ActivityEvent struct {
	// Steps is structured task progress, when the activity carries a plan.
	Steps []TaskStep
	ID    string
	// ThreadID identifies the thread that produced the activity. Use
	// Conversation.IsRootThread to determine whether it is the root thread.
	ThreadID ThreadID
	Kind     ActivityKind
	Status   Status
	Label    string
	Detail   string
	// Tool is the provider-native tool name, when the activity is a tool call.
	// Status updates to the same activity may leave it empty.
	Tool string
	// ExitCode is a finished command's exit code, when the provider reports
	// it.
	ExitCode *int
	// Diff is the unified diff of a file change, with a "--- "/"+++ " header
	// for each file, when the provider tells it. Empty for a diff longer
	// than the bound.
	Diff string
	// MCP is the activity's MCP tool call, for an MCP Apps host. Status
	// updates to the same activity may carry only the result.
	MCP *MCPCall
	// Background marks work that runs on after the call that started it,
	// such as a background shell command. It stays running until the
	// provider reports its end, and status updates keep the mark.
	Background bool
	TextOffset int
	Time       time.Time
}

func (ActivityEvent) streamEvent() {}

// MCPCall is an MCP tool call of the conversation: its server, tool and
// arguments, and once it finished, its MCP result. ResourceURI is the ui://
// resource of the tool's view, when the provider names it with the call;
// see Conversation.MCPToolResource otherwise.
type MCPCall = providers.MCPCall

// Result is the settled outcome of a conversation.
//
// Message is the provider-neutral assistant response assembled from Stream.
// Output holds captured stdout unless discarded. Stderr retains a bounded tail;
// StderrTruncated reports whether earlier captured bytes were omitted. ExitCode
// and ExitOK are always populated once Wait returns, even when the returned
// error is non-nil.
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
	// Stderr retains the trailing 256 KiB of captured stderr, including line
	// endings. A protocol error may append a diagnostic after this tail.
	Stderr string
	// StderrTruncated reports whether any captured stderr bytes were omitted
	// to retain the bounded tail. It is false for empty or complete capture,
	// including capture that exactly fills the bound.
	StderrTruncated bool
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
	warningHandler     func(operation string, fields []string)

	// owner marks every process the client's conversations start; see
	owner string

	mu           sync.Mutex
	tracked      map[*Conversation]struct{}
	cleaned      bool
	cleanupDone  chan struct{}
	cleanupErr   error
	captures     map[*retainedCapture]struct{}
	leftScanMu   sync.Mutex
	leftScanWait *leftProcessScan
}

type leftProcessScan struct {
	done []LeftProcess
	err  error
	wait chan struct{}
}

// New returns a client with the supplied options. Call Close on the returned
// client when it is no longer needed to stop and release owned conversations.
//
// Available options:
//
//   - [WithHook] adds a passive lifecycle callback for every conversation.
//   - [WithInteractionHandler] configures the default interaction handler.
//   - [WithWarningHandler] handles warnings about ignored request fields.
func New(opts ...Option) *Client {
	c := &Client{
		owner:   newProcessOwner(),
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
// client. It is safe to call more than once.  Close also ends the processes that
// finished conversations left running, such as a dev server a CLI started detached, so
// none outlives the client. On platforms without ownership cleanup, Close returns
// an error matching errors.ErrUnsupported instead of reporting success.
// Concurrent and repeated calls wait for and return the same cleanup result.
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
// call more than once; all calls wait for and return the same cleanup result.
func (c *Client) cleanup() error {
	c.mu.Lock()
	if c.cleaned {
		done := c.cleanupDone
		c.mu.Unlock()
		<-done
		return c.cleanupErr
	}
	c.cleaned = true
	c.cleanupDone = make(chan struct{})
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
	if err := proc.KillOwned(c.owner); err != nil {
		cleanupErr = errors.Join(cleanupErr, fmt.Errorf("end processes left by conversations: %w", err))
	}
	cleanupErr = errors.Join(cleanupErr, c.closeCaptures())
	c.mu.Lock()
	c.cleanupErr = cleanupErr
	close(c.cleanupDone)
	c.mu.Unlock()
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

// WithWarningHandler handles warnings about request fields ignored by SignIn,
// SignOut and DescribeSession. The handler receives the operation name and a
// sorted list of field names, never their values, once per call with ignored
// fields. It runs synchronously and may be called concurrently by concurrent
// operations. A nil handler uses slog.Warn with operation and fields attributes;
// pass an explicit no-op function to suppress warnings.
func WithWarningHandler(handler func(operation string, fields []string)) Option {
	return func(c *Client) {
		c.warningHandler = handler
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

// ReplayGapEvent reports events no longer retained for this subscriber.
type ReplayGapEvent struct {
	DroppedEvents int `json:"droppedEvents"`
}

func (ReplayGapEvent) streamEvent() {}

// TaskStatus is the progress of a step in a task list.
type TaskStatus string

const (
	TaskStatusPending   TaskStatus = providers.TaskPending
	TaskStatusRunning   TaskStatus = providers.TaskRunning
	TaskStatusCompleted TaskStatus = providers.TaskCompleted
)

// TaskStep is one item of a provider's plan.
type TaskStep struct {
	Text   string     `json:"text"`
	Status TaskStatus `json:"status"`
}
