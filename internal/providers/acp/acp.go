// Package acp adapts Agent Client Protocol agents onto a3's provider-neutral
// conversation runtime.
//
// coder/acp-go-sdk owns the ACP JSON-RPC transport and wire types. This package
// owns a3-specific session orchestration, prompt queuing, activity projection,
// interaction mapping, and process shutdown.
package acp

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	acpsdk "github.com/coder/acp-go-sdk"

	"github.com/grafana/a3/internal/providers"
)

// maxActivityDetailBytes bounds provider detail copied into activities.
const maxActivityDetailBytes = 2048

// Config contains the provider-neutral values needed to run one ACP session.
type Config struct {
	// GoalObjective requests Antigravity's advertised /goal command.
	GoalObjective string
	// Agent names the provider in protocol errors and is not sent to the agent.
	Agent string
	// Prompt is the initial prompt, sent once the session exists.
	Prompt string
	// Workdir is the session working directory.
	Workdir string
	// Session is the native session ID to resume, when the agent can load one.
	Session string
	// Model is the native model ID applied before the first prompt.
	Model string
	// MCPServers are streamable HTTP MCP servers added to the session.
	MCPServers []MCPServer
	// UnadvertisedHTTPMCP reports an agent that accepts HTTP MCP servers
	// without advertising mcpCapabilities.http, as Antigravity 1.5 does.
	UnadvertisedHTTPMCP bool
	// Mode is the native session mode ID applied before the first prompt.
	Mode string
	// ThoughtLevel is the value of the session option of category
	// thought_level, applied after the model.
	ThoughtLevel string
	// ThoughtLevelIfOffered applies ThoughtLevel only when the model offers
	// it; another model keeps its own level instead of failing the run.
	ThoughtLevelIfOffered bool
	// RewindSession returns the session to load in place of Session. It runs
	// after initialize, so it may use a server the agent starts before its
	// ACP connection, as OpenCode's does.
	RewindSession func(ctx context.Context, session string) (string, error)
	// SystemPromptAppend is sent in session/new and session/load through
	// Antigravity's _meta.antigravity.systemPrompt.append extension.
	SystemPromptAppend string
	// AdditionalDirectories are sent in session/new and session/load when the
	// agent advertises sessionCapabilities.additionalDirectories. Without it
	// they are left out: the agent then asks before it uses them, as it did
	// before.
	AdditionalDirectories []string
	// PreapprovedTitles are tool-call titles whose permission prompt is
	// approved once without publishing an interaction.
	PreapprovedTitles []string
	// PreapprovedMCPTools maps preapproved MCP server names to their allowed
	// tool names, for agents that also send proxied "MCP Tool <tool>" prompts
	// naming ServerName and ToolName in rawInput.
	PreapprovedMCPTools map[string][]string
	// PreferResume uses session/resume instead of session/load when the agent
	// advertises sessionCapabilities.resume, avoiding full history replay.
	PreferResume bool
	// Describe opens the session, reports its options through
	// Callbacks.SessionOptions and completes without sending a prompt.
	Describe bool
	// AuthMethod is the sign-in method sent with authenticate when the agent refuses the
	// session. Empty fails the run with the agent's error, because a method can start an
	// interactive sign-in that opens a browser.  authenticates with the agent's first
	// method.
	AuthMethod string
	// SignIn sends authenticate with AuthMethod right after initialize and
	// completes, without a session.
	SignIn bool
	// SignOut sends logout right after initialize and completes, without a
	// session. The run fails when the agent does not advertise
	// agentCapabilities.auth.logout.
	SignOut bool
	// Images go after the text of Prompt. The run fails when the agent does
	// not advertise promptCapabilities.image.
	Images []providers.Image
	// Attachments are non-image files sent with Prompt as native audio, PDF
	// resource links, or embedded text resources when the agent advertises
	// the matching promptCapabilities.
	Attachments []providers.Attachment
	// PendingQuestionTool is the agent's own question tool that the next
	// prompt answers, such as Antigravity's ask_question. Nil leaves its calls
	// as plain activity.
	PendingQuestionTool *PendingQuestionTool
	// HoldAfterPrompt reports work that the agent keeps after its last
	// prompt ends, such as Antigravity's detached subagents. While it reports
	// true, up to maxBackgroundHold, the run stays open, so the reply that the
	// agent writes when that work reports back belongs to the run. Nil holds
	// nothing.
	HoldAfterPrompt func() bool
	// PromptInactivityTimeout bounds how long an in-flight session/prompt may
	// go without agent progress before the runtime fails and tears down the
	// connection. Pending permission or question prompts pause the timer.
	// Zero disables the check.
	//
	PromptInactivityTimeout time.Duration
}

const (
	// maxBackgroundHold bounds the time a run stays open after its last
	// prompt for Config.HoldAfterPrompt.
	//

	maxBackgroundHold = 30 * time.Minute
	// backgroundHoldPoll is how often the hold asks again.
	backgroundHoldPoll = 250 * time.Millisecond
)

// SessionOptions are the choices an agent offers for a session, once its
// model is selected: the thought levels depend on the model.
type SessionOptions struct {
	Models        []SessionChoice
	CurrentModel  string
	Modes         []SessionChoice
	CurrentMode   string
	ThoughtLevels []SessionChoice
}

// SessionChoice is one value of a session option.
type SessionChoice struct {
	ID   string
	Name string
}

// MCPServer is one MCP server for session/new and session/load: a
// streamable HTTP server at URL, or a stdio server that the agent starts
// with Command, Args and Env.
type MCPServer struct {
	Name    string
	URL     string
	Headers []Header
	Command string
	Args    []string
	Env     []Header
}

// Header is one HTTP header sent to an MCP server, or one environment
// variable of a stdio server.
type Header struct {
	Name  string
	Value string
}

// Text is one assistant text delta.
type Text struct {
	// ID identifies the logical assistant message.
	ID string
	// Delta is newly streamed text.
	Delta string
}

// Activity is one normalized agent activity update.
type Activity struct {
	Steps []providers.TaskStep
	// ID is the native activity identifier.
	ID string
	// Kind is the provider-neutral activity kind.
	Kind string
	// Status is the provider-neutral activity status.
	Status string
	// Label is a compact activity description.
	Label string
	// Detail is bounded provider detail.
	Detail string
	// Tool is the ACP tool kind, such as read or search, which Kind folds
	// into tool.
	Tool string
}

// Completion describes the terminal state of one ACP run.
type Completion struct {
	// Status is the provider-neutral terminal status.
	Status string
	// Err is the terminal protocol error, when the run failed.
	Err error
}

// Callbacks project ACP protocol events into root orchestration.
type Callbacks struct {
	Goal func(*providers.Goal)
	// TextEnd marks a reply boundary while the native run remains open.
	TextEnd func()
	// BackgroundOnly reports a hold for detached work with no active steer.
	BackgroundOnly func()
	Text           func(Text)
	// Reasoning receives thought chunks. When nil, thoughts are reported as a
	// reasoning activity instead.
	Reasoning func(Text)
	// ContextUsage receives the context window after each model reply.
	ContextUsage func(providers.ContextUsage)
	// SessionOptions receives the session's choices before the first prompt.
	SessionOptions func(SessionOptions)
	Activity       func(Activity)
	Interaction    func(Interaction)
	Continuation   func(string) error
	Complete       func(Completion)
	Error          func(error)
}

type requestWait struct {
	id   string
	done chan struct{}
}

// Runtime manages one ACP agent connection over stdio.
type Runtime struct {
	stdin       *lockedWriteCloser
	agentOutput *io.PipeWriter
	conn        *acpsdk.ClientSideConnection
	ctx         context.Context
	cancel      context.CancelFunc
	config      Config
	callbacks   Callbacks
	wake        chan struct{}
	startReady  chan struct{}
	startOnce   sync.Once

	mu sync.Mutex

	goalEventsMu       sync.Mutex
	goalCommandSession string
	goalCommandOffered bool
	goalRunning        bool
	started            bool
	request            *requestWait
	queued             []string
	closing            bool
	settled            bool
	loading            bool
	sessionID          string
	promptActive       bool
	interrupt          bool
	// promptSent reports that the active prompt reached the agent, so a
	// steer cannot overtake it; steers counts the steers the agent has not
	// answered yet, and steerDone wakes the run when one is answered.

	promptSent         bool
	holdingAfterPrompt bool
	steerStart         chan struct{}
	steers             int
	steerDone          chan struct{}
	// sentWait, when set, closes when the active prompt reaches the agent
	// or the run settles: a steer that came before then waits on it.
	sentWait chan struct{}
	// lastProgress records the last agent update or user-prompt boundary for
	// Config.PromptInactivityTimeout.
	lastProgress time.Time

	nextPermissionID int64
	permissions      map[string]*permissionRequest
	active           map[string]Activity
	toolCalls        map[string]Activity
	// toolInputs holds bounded approval fields extracted from the latest
	// non-empty rawInput and file locations per active tool call ID.
	// toolExitCodes retains a command's exit code across partial updates until
	// the call reaches a terminal status.

	toolInputs    map[string]trackedToolInput
	toolExitCodes map[string]int
	// plans holds the plan text of each running Cursor createPlan call.

	plans map[string]string
	// questions are the question interactions waiting for the caller;
	// questionCalls names the native tool of each question tool call;
	// askedCalls are the PendingQuestionTool calls already published, and
	// unanswered counts those the next prompt has not answered yet, which
	// keeps the run open.

	questions     map[string]*questionPrompt
	questionCalls map[string]string
	askedCalls    map[string]bool
	unanswered    int
	promptCaps    acpsdk.PromptCapabilities
	// manageTaskCalls, backgroundTasks, and taskSourceLabels format native
	// manage_task activities and pair background task IDs with the command or
	// workflow that started them.

	manageTaskCalls  map[string]Activity
	mcpToolCalls     map[string]bool
	backgroundTasks  map[string]string
	taskSourceLabels map[string]string
}

// NewRuntime creates an ACP runtime writing client messages to stdin.
func NewRuntime(stdin io.WriteCloser, config Config, callbacks Callbacks) *Runtime {
	ctx, cancel := context.WithCancel(context.Background())
	agentOutput, sdkInput := io.Pipe()
	input := &lockedWriteCloser{writer: stdin}
	runtime := &Runtime{
		stdin:       input,
		agentOutput: sdkInput,
		ctx:         ctx,
		cancel:      cancel,
		config:      config,
		callbacks:   callbacks,
		wake:        make(chan struct{}, 1),
		steerDone:   make(chan struct{}, 1),
		steerStart:  make(chan struct{}, 1),
		startReady:  make(chan struct{}),
		permissions: make(map[string]*permissionRequest),
		active:      make(map[string]Activity),
		toolCalls:   make(map[string]Activity),
	}
	if config.Prompt != "" {
		runtime.queued = append(runtime.queued, config.Prompt)
	}
	input.observe = runtime.observeClientWrite
	runtime.conn = acpsdk.NewClientSideConnection(runtime, input, agentOutput)
	runtime.conn.SetLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
	return runtime
}

// Start begins the mandatory initialize handshake.
func (r *Runtime) Start() error {
	r.mu.Lock()
	if r.started {
		r.mu.Unlock()
		return fmt.Errorf("%s ACP runtime already started", r.config.Agent)
	}
	if r.settled {
		r.mu.Unlock()
		return fmt.Errorf("%s ACP runtime is closed", r.config.Agent)
	}
	r.started = true
	r.mu.Unlock()

	go r.run()
	<-r.startReady
	return nil
}

// HandleLine validates and forwards one ACP JSON-RPC record from agent stdout
// to the SDK. Responses wait until a3 has applied their state transition so
// process EOF cannot overtake terminal completion.
func (r *Runtime) HandleLine(line string) {
	if strings.TrimSpace(line) == "" {
		return
	}
	var message struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	if err := json.Unmarshal([]byte(line), &message); err != nil {
		r.fail(fmt.Errorf("decode %s ACP JSON-RPC: %w", r.config.Agent, err))
		return
	}

	if message.Method == cursorAskQuestionMethod && hasJSONRPCID(message.ID) {
		r.askCursorQuestions(message.ID, line)
		return
	}

	wait := r.responseWait(message.ID, message.Method)
	if _, err := io.WriteString(r.agentOutput, line+"\n"); err != nil {
		if !r.Completed() && !errors.Is(err, io.ErrClosedPipe) {
			r.fail(fmt.Errorf("forward %s ACP JSON-RPC: %w", r.config.Agent, err))
		}
		return
	}
	if wait != nil {
		<-wait.done
	}
}

// Send queues one follow-up prompt. Prompts are sent one at a time because ACP
// agents accept a single active prompt turn per session.
func (r *Runtime) Send(ctx context.Context, text string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	r.mu.Lock()
	if r.settled || r.closing {
		r.mu.Unlock()
		return fmt.Errorf("%s ACP input is closed", r.config.Agent)
	}
	r.queued = append(r.queued, text)
	r.mu.Unlock()
	r.signal()
	return nil
}

// Interrupt asks the agent to cancel the active prompt turn. Before the session
// exists one cancellation is queued and sent as soon as it is created.
func (r *Runtime) Interrupt(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	r.mu.Lock()
	if r.settled {
		r.mu.Unlock()
		return nil
	}
	if r.sessionID == "" {
		r.interrupt = true
		r.mu.Unlock()
		return nil
	}
	sessionID := r.sessionID
	// A run that waits for the answers to a pending question call has no prompt to cancel,
	// so it stops.
	waiting := !r.promptActive && r.unanswered > 0
	r.mu.Unlock()
	if waiting {
		r.complete("stopped", nil)
		return nil
	}
	return r.cancelSession(ctx, sessionID)
}

// FinishInput reports that no further prompts will be sent. The run settles once
// the active prompt turn resolves.
func (r *Runtime) FinishInput() error {
	r.mu.Lock()
	if r.closing {
		r.mu.Unlock()
		return nil
	}
	r.closing = true
	r.mu.Unlock()
	r.signal()
	return nil
}

// Stop cancels the active turn and settles the run as stopped.
func (r *Runtime) Stop() error {
	r.mu.Lock()
	if r.settled {
		r.mu.Unlock()
		return nil
	}
	r.closing = true
	r.queued = nil
	sessionID := r.sessionID
	inFlight := r.promptActive
	r.mu.Unlock()

	var cancelErr error
	if sessionID != "" && inFlight {
		cancelErr = r.cancelSession(context.Background(), sessionID)
	}
	r.complete("stopped", nil)
	return cancelErr
}

// Completed reports whether the run reached a terminal state.
func (r *Runtime) Completed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.settled
}

func (r *Runtime) run() {
	defer r.startOnce.Do(func() { close(r.startReady) })

	initialized, ok := r.initialize()
	if !ok {
		return
	}
	if r.config.SignIn {
		r.signIn(initialized.AuthMethods)
		return
	}
	if r.config.SignOut {
		r.signOut(initialized.AgentCapabilities.Auth.Logout != nil)
		return
	}

	if r.hasHTTPMCPServer() && !initialized.AgentCapabilities.McpCapabilities.Http && !r.config.UnadvertisedHTTPMCP {
		r.fail(fmt.Errorf("%s ACP agent does not support HTTP MCP servers", r.config.Agent))
		return
	}
	if r.config.SystemPromptAppend != "" && !appendsAntigravitySystemPrompt(initialized.AgentCapabilities.Meta) {
		r.fail(fmt.Errorf("%s ACP agent cannot append to its system prompt; update it", r.config.Agent))
		return
	}

	directories := r.config.AdditionalDirectories
	if initialized.AgentCapabilities.SessionCapabilities.AdditionalDirectories == nil {
		directories = nil
	}
	if len(r.config.Images) > 0 && !initialized.AgentCapabilities.PromptCapabilities.Image {
		r.fail(fmt.Errorf("%s ACP agent does not accept images", r.config.Agent))
		return
	}
	r.promptCaps = initialized.AgentCapabilities.PromptCapabilities

	if r.config.Session != "" && r.config.RewindSession != nil {
		session, err := r.config.RewindSession(r.ctx, r.config.Session)
		if err != nil {
			if !r.Completed() {
				r.fail(fmt.Errorf("rewind the %s session: %w", r.config.Agent, err))
			}
			return
		}
		r.config.Session = session
	}
	meta, err := acpsdk.NewMeta(r.sessionMeta())
	if err != nil {
		r.fail(fmt.Errorf("encode ACP session metadata: %w", err))
		return
	}
	sessionID, options, modes, err, sessionWait := r.openSession(initialized.AgentCapabilities, directories, meta)
	if err != nil {
		if r.Completed() {
			r.endRequest(sessionWait)
			return
		}
		sessionErr := fmt.Errorf("%s ACP session: %s", r.config.Agent, requestErrorMessage(err))
		authMethod := advertisedAuthMethod(initialized.AuthMethods, r.config.AuthMethod)
		if authMethod == "" && r.config.Agent == "cursor" {
			authMethod = advertisedAuthMethod(initialized.AuthMethods, "cursor_login")
		}
		if authMethod == "" {
			r.fail(sessionErr)
			r.endRequest(sessionWait)
			return
		}
		r.endRequest(sessionWait)
		authErr, authWait := r.authenticate(authMethod)
		if authErr != nil {
			if r.Completed() {
				r.endRequest(authWait)
				return
			}
			r.fail(sessionErr)
			r.endRequest(authWait)
			return
		}
		r.endRequest(authWait)
		sessionID, options, modes, err, sessionWait = r.openSession(initialized.AgentCapabilities, directories, meta)
		if err != nil {
			if r.Completed() {
				r.endRequest(sessionWait)
				return
			}
			r.fail(fmt.Errorf("%s ACP session: %s", r.config.Agent, requestErrorMessage(err)))
			r.endRequest(sessionWait)
			return
		}
	}
	if sessionID == "" {
		r.fail(fmt.Errorf("%s ACP session: missing session id", r.config.Agent))
		r.endRequest(sessionWait)
		return
	}

	r.mu.Lock()
	if r.settled {
		r.mu.Unlock()
		r.endRequest(sessionWait)
		return
	}
	r.sessionID = sessionID
	interrupt := r.interrupt
	r.interrupt = false
	r.mu.Unlock()

	if r.callbacks.Continuation != nil {
		if err := r.callbacks.Continuation(sessionID); err != nil {
			r.fail(fmt.Errorf("capture %s session: %w", r.config.Agent, err))
			r.endRequest(sessionWait)
			return
		}
	}
	if interrupt {
		if err := r.cancelSession(r.ctx, sessionID); err != nil {
			r.fail(fmt.Errorf("write %s ACP session/cancel: %w", r.config.Agent, err))
			r.endRequest(sessionWait)
			return
		}
	}
	var modelConfig acpsdk.SessionConfigId
	if r.config.Model != "" {
		configID, ok := modelConfigID(options)
		if !ok {
			r.fail(fmt.Errorf("%s cannot select model %q: agent advertised no model configuration", r.config.Agent, r.config.Model))
			r.endRequest(sessionWait)
			return
		}
		modelConfig = configID
	}
	if r.config.Mode != "" && !offersMode(modes, options, r.config.Mode) {
		r.fail(fmt.Errorf("%s cannot select mode %q: agent does not offer it", r.config.Agent, r.config.Mode))
		r.endRequest(sessionWait)
		return
	}
	r.endRequest(sessionWait)

	if r.config.Model != "" {
		modelOptions, modelErr, modelWait := r.setModel(sessionID, modelConfig, r.config.Model)
		if modelErr != nil {
			if r.Completed() {
				r.endRequest(modelWait)
				return
			}
			r.fail(fmt.Errorf("%s cannot select model %q: %s", r.config.Agent, r.config.Model, requestErrorMessage(modelErr)))
			r.endRequest(modelWait)
			return
		}
		r.endRequest(modelWait)
		// The model decides which thought levels the agent offers.
		options = modelOptions
	}
	if r.config.ThoughtLevel != "" {
		levelErr, levelWait := r.setThoughtLevel(sessionID, options, r.config.ThoughtLevel)
		if levelErr != nil {
			if r.Completed() {
				r.endRequest(levelWait)
				return
			}
			r.fail(fmt.Errorf("%s cannot select thought level %q: %s", r.config.Agent, r.config.ThoughtLevel, requestErrorMessage(levelErr)))
			r.endRequest(levelWait)
			return
		}
		r.endRequest(levelWait)
	}
	if r.config.Mode != "" {
		modeErr, modeWait := r.setMode(sessionID, r.config.Mode)
		if modeErr != nil {
			if r.Completed() {
				r.endRequest(modeWait)
				return
			}
			r.fail(fmt.Errorf("%s cannot select mode %q: %s", r.config.Agent, r.config.Mode, requestErrorMessage(modeErr)))
			r.endRequest(modeWait)
			return
		}
		r.endRequest(modeWait)
	}

	if r.callbacks.SessionOptions != nil {
		r.callbacks.SessionOptions(describeSession(options, modes))
	}
	if r.config.Describe {
		r.complete("completed", nil)
		return
	}
	r.runPrompts(sessionID)
}

// describeSession lists the select options of category model and
// thought_level, and the session modes.
func describeSession(options []acpsdk.SessionConfigOption, modes *acpsdk.SessionModeState) SessionOptions {
	var described SessionOptions
	for _, option := range options {
		if option.Select == nil || option.Select.Category == nil {
			continue
		}
		switch string(*option.Select.Category) {
		case "model":
			described.Models = selectChoices(option.Select.Options)
			described.CurrentModel = string(option.Select.CurrentValue)
		case "thought_level":
			described.ThoughtLevels = selectChoices(option.Select.Options)
		}
	}
	if modes != nil {
		described.CurrentMode = string(modes.CurrentModeId)
		for _, mode := range modes.AvailableModes {
			described.Modes = append(described.Modes, SessionChoice{ID: string(mode.Id), Name: mode.Name})
		}
	}
	return described
}

func selectChoices(options acpsdk.SessionConfigSelectOptions) []SessionChoice {
	var choices []SessionChoice
	add := func(option acpsdk.SessionConfigSelectOption) {
		choices = append(choices, SessionChoice{ID: string(option.Value), Name: option.Name})
	}
	if options.Ungrouped != nil {
		for _, option := range *options.Ungrouped {
			add(option)
		}
	}
	if options.Grouped != nil {
		for _, group := range *options.Grouped {
			for _, option := range group.Options {
				add(option)
			}
		}
	}
	return choices
}

func (r *Runtime) initialize() (acpsdk.InitializeResponse, bool) {
	wait := r.beginRequest()
	defer r.endRequest(wait)

	response, err := r.conn.Initialize(r.ctx, acpsdk.InitializeRequest{
		ProtocolVersion: acpsdk.ProtocolVersion(acpsdk.ProtocolVersionNumber),
		ClientCapabilities: acpsdk.ClientCapabilities{
			Fs:       acpsdk.FileSystemCapabilities{},
			Terminal: false,
		},
	})
	if err != nil {
		if !r.Completed() {
			r.fail(fmt.Errorf("%s ACP initialize: %s", r.config.Agent, requestErrorMessage(err)))
		}
		return acpsdk.InitializeResponse{}, false
	}
	if response.ProtocolVersion != acpsdk.ProtocolVersion(acpsdk.ProtocolVersionNumber) {
		r.fail(fmt.Errorf("%s ACP initialize: unsupported protocol version %d", r.config.Agent, response.ProtocolVersion))
		return acpsdk.InitializeResponse{}, false
	}
	return response, true
}

func (r *Runtime) authenticate(methodID string) (error, *requestWait) {
	wait := r.beginRequest()
	_, err := r.conn.Authenticate(r.ctx, acpsdk.AuthenticateRequest{MethodId: acpsdk.AuthMethodId(methodID)})
	return err, wait
}

func (r *Runtime) openSession(caps acpsdk.AgentCapabilities, directories []string, meta acpsdk.Meta) (string, []acpsdk.SessionConfigOption, *acpsdk.SessionModeState, error, *requestWait) {
	if r.config.Session != "" && r.config.PreferResume && caps.SessionCapabilities.Resume != nil {
		wait := r.beginRequest()
		response, err := r.conn.ResumeSession(r.ctx, acpsdk.ResumeSessionRequest{
			Meta:                  meta,
			SessionId:             acpsdk.SessionId(r.config.Session),
			Cwd:                   r.config.Workdir,
			McpServers:            r.sessionMCPServers(),
			AdditionalDirectories: directories,
		})
		if err == nil || !caps.LoadSession || r.Completed() {
			return r.config.Session, response.ConfigOptions, response.Modes, err, wait
		}
		r.endRequest(wait)
	}
	if r.config.Session != "" && caps.LoadSession {
		r.mu.Lock()
		r.loading = true
		r.mu.Unlock()

		wait := r.beginRequest()
		response, err := r.conn.LoadSession(r.ctx, acpsdk.LoadSessionRequest{
			Meta:       meta,
			SessionId:  acpsdk.SessionId(r.config.Session),
			Cwd:        r.config.Workdir,
			McpServers: r.sessionMCPServers(),

			AdditionalDirectories: directories,
		})
		r.mu.Lock()
		r.loading = false
		r.mu.Unlock()
		return r.config.Session, response.ConfigOptions, response.Modes, err, wait
	}

	wait := r.beginRequest()
	response, err := r.conn.NewSession(r.ctx, acpsdk.NewSessionRequest{
		Meta:       meta,
		Cwd:        r.config.Workdir,
		McpServers: r.sessionMCPServers(),

		AdditionalDirectories: directories,
	})
	return string(response.SessionId), response.ConfigOptions, response.Modes, err, wait
}

// sessionMeta returns the session/new and session/load extension fields.
func (r *Runtime) sessionMeta() map[string]any {
	if r.config.SystemPromptAppend == "" {
		return nil
	}
	return map[string]any{"antigravity": map[string]any{
		"systemPrompt": map[string]any{"append": r.config.SystemPromptAppend},
	}}
}

// appendsAntigravitySystemPrompt reports the initialize capability
// _meta.antigravity.systemPrompt.append. An agent without it ignores the
// session field, so the instructions would be lost silently.
func appendsAntigravitySystemPrompt(meta acpsdk.Meta) bool {
	var extension map[string]any
	if err := meta.Get("antigravity", &extension); err != nil {
		return false
	}
	systemPrompt, _ := extension["systemPrompt"].(map[string]any)
	supported, _ := systemPrompt["append"].(bool)
	return supported
}

// offersMode reports a mode in the session's modes or, for an agent that
// reports none, such as OpenCode 1.19, in its select option of category mode.
// session/set_mode selects either.
func offersMode(modes *acpsdk.SessionModeState, options []acpsdk.SessionConfigOption, mode string) bool {
	if modes == nil {
		for _, option := range options {
			if option.Select != nil && option.Select.Category != nil && string(*option.Select.Category) == "mode" &&
				slices.Contains(selectValues(option.Select.Options), mode) {
				return true
			}
		}
		return false
	}
	for _, offered := range modes.AvailableModes {
		if string(offered.Id) == mode {
			return true
		}
	}
	return false
}

func (r *Runtime) setMode(sessionID, mode string) (error, *requestWait) {
	wait := r.beginRequest()
	_, err := r.conn.SetSessionMode(r.ctx, acpsdk.SetSessionModeRequest{
		SessionId: acpsdk.SessionId(sessionID),
		ModeId:    acpsdk.SessionModeId(mode),
	})
	return err, wait
}

// hasHTTPMCPServer reports an HTTP server in the session's MCP servers,
// which the agent must advertise it takes.
func (r *Runtime) hasHTTPMCPServer() bool {
	for _, server := range r.config.MCPServers {
		if server.Command == "" {
			return true
		}
	}
	return false
}

// sessionMCPServers returns a non-nil list because ACP requires the field.
func (r *Runtime) sessionMCPServers() []acpsdk.McpServer {
	servers := make([]acpsdk.McpServer, 0, len(r.config.MCPServers))
	for _, server := range r.config.MCPServers {
		if server.Command != "" {
			// Every ACP agent must take a stdio server.
			env := make([]acpsdk.EnvVariable, 0, len(server.Env))
			for _, variable := range server.Env {
				env = append(env, acpsdk.EnvVariable{Name: variable.Name, Value: variable.Value})
			}
			args := server.Args
			if args == nil {
				args = []string{}
			}
			servers = append(servers, acpsdk.McpServer{Stdio: &acpsdk.McpServerStdio{
				Name: server.Name, Command: server.Command, Args: args, Env: env,
			}})
			continue
		}
		headers := make([]acpsdk.HttpHeader, 0, len(server.Headers))
		for _, header := range server.Headers {
			headers = append(headers, acpsdk.HttpHeader{Name: header.Name, Value: header.Value})
		}
		servers = append(servers, acpsdk.McpServer{Http: &acpsdk.McpServerHttpInline{
			Type:    "http",
			Name:    server.Name,
			Url:     server.URL,
			Headers: headers,
		}})
	}
	return servers
}

// setModel selects the model and returns the session options it leaves.
func (r *Runtime) setModel(sessionID string, configID acpsdk.SessionConfigId, model string) ([]acpsdk.SessionConfigOption, error, *requestWait) {
	wait := r.beginRequest()
	response, err := r.conn.SetSessionConfigOption(r.ctx, acpsdk.SetSessionConfigOptionRequest{
		ValueId: &acpsdk.SetSessionConfigOptionValueId{
			SessionId: acpsdk.SessionId(sessionID),
			ConfigId:  configID,
			Value:     acpsdk.SessionConfigValueId(model),
		},
	})
	return response.ConfigOptions, err, wait
}

// setThoughtLevel selects level on the session option of category
// thought_level, which must offer it.
func (r *Runtime) setThoughtLevel(sessionID string, options []acpsdk.SessionConfigOption, level string) (error, *requestWait) {
	wait := r.beginRequest()
	configID, offered := thoughtLevelConfig(options)
	if r.config.ThoughtLevelIfOffered && !slices.Contains(offered, level) {
		return nil, wait
	}
	if configID == "" {
		return errors.New("the agent offers no thought level for this model"), wait
	}
	if !slices.Contains(offered, level) {
		return fmt.Errorf("this model offers %s", strings.Join(offered, ", ")), wait
	}
	_, err := r.conn.SetSessionConfigOption(r.ctx, acpsdk.SetSessionConfigOptionRequest{
		ValueId: &acpsdk.SetSessionConfigOptionValueId{
			SessionId: acpsdk.SessionId(sessionID),
			ConfigId:  configID,
			Value:     acpsdk.SessionConfigValueId(level),
		},
	})
	return err, wait
}

// thoughtLevelConfig returns the thought_level option and its values.
func thoughtLevelConfig(options []acpsdk.SessionConfigOption) (acpsdk.SessionConfigId, []string) {
	for _, option := range options {
		if option.Select == nil || option.Select.Category == nil || string(*option.Select.Category) != "thought_level" {
			continue
		}
		return option.Select.Id, selectValues(option.Select.Options)
	}
	return "", nil
}

func (r *Runtime) runPrompts(sessionID string) {
	// The images and attachments belong to Config.Prompt, the first prompt queued.
	images := r.config.Images
	attachments := r.config.Attachments
	goalPrompt := r.config.GoalObjective != ""
	for {
		text, ok := r.nextPrompt()
		if !ok {
			return
		}
		prompt := []acpsdk.ContentBlock{acpsdk.TextBlock(text)}
		imageBytes := 0
		for _, image := range images {
			prompt = append(prompt, acpsdk.ImageBlock(image.Data, image.MediaType))
			imageBytes += len(image.Data) * 3 / 4
		}
		if len(attachments) > 0 {
			prompt = append(prompt, attachmentBlocks(attachments, r.promptCaps, imageBytes)...)
		}
		images = nil
		attachments = nil

		if goalPrompt {
			goalPrompt = false
			allowed, err := r.beginGoalPrompt(sessionID)
			if err != nil {
				r.fail(err)
				return
			}
			if !allowed {
				return
			}
		}
		wait := r.beginRequest()
		stopWatch := r.startPromptInactivityWatch()
		response, err := r.conn.Prompt(r.ctx, acpsdk.PromptRequest{
			SessionId: acpsdk.SessionId(sessionID),
			Prompt:    prompt,
		})
		stopWatch()
		// A steer that came as this prompt ended runs as one more turn of the agent, and
		// detached work such as Antigravity's subagents or background tasks keeps the run
		// open until it finishes and the root replies. A steer can also arrive during that
		// hold.
		if err == nil && response.StopReason != acpsdk.StopReasonCancelled {
			wait = r.settlePromptWork(wait)
		}

		r.mu.Lock()
		r.promptActive = false
		r.promptSent = false
		settled := r.settled
		closing := r.closing
		// The answers to a pending question call come as the next prompt.
		queued := len(r.queued) + r.unanswered
		r.mu.Unlock()
		if settled {
			r.endRequest(wait)
			return
		}
		if err != nil {
			r.fail(fmt.Errorf("%s ACP prompt: %s", r.config.Agent, requestErrorMessage(err)))
			r.endRequest(wait)
			return
		}
		if response.StopReason == acpsdk.StopReasonCancelled {
			r.complete("stopped", nil)
			r.endRequest(wait)
			return
		}
		if response.StopReason == acpsdk.StopReasonRefusal {
			r.fail(fmt.Errorf("%s refused the prompt", r.config.Agent))
			r.endRequest(wait)
			return
		}
		if closing && queued == 0 {
			r.complete("completed", nil)
			r.endRequest(wait)
			return
		}
		r.endRequest(wait)
	}
}

// holdsAfterPrompt reports a last prompt that ended while the agent keeps
// work of its own.
func (r *Runtime) holdsAfterPrompt() bool {
	if r.config.HoldAfterPrompt == nil {
		return false
	}
	r.mu.Lock()
	last := r.closing && !r.settled && len(r.queued) == 0 && r.unanswered == 0
	r.mu.Unlock()
	return last && r.config.HoldAfterPrompt()
}

// settlePromptWork waits for in-flight steers and detached agent work after a
// prompt returns, releasing wait before blocking so agent updates and steer
// responses can be read.
func (r *Runtime) settlePromptWork(wait *requestWait) *requestWait {
	deadline := time.Now().Add(maxBackgroundHold)
	released := false
	release := func() {
		if released {
			return
		}
		r.endRequest(wait)
		wait = &requestWait{done: make(chan struct{})}
		released = true
	}
	for {
		if r.ctx.Err() != nil {
			return wait
		}
		switch {
		case r.awaitingSteers():
			release()
			stopWatch := r.startPromptInactivityWatch()
			r.awaitSteers()
			stopWatch()
			deadline = time.Now().Add(maxBackgroundHold)
		case r.holdsAfterPrompt() && time.Now().Before(deadline):
			release()
			r.holdAfterPrompt(deadline)
		default:
			return wait
		}
	}
}

// holdAfterPrompt waits until Config.HoldAfterPrompt reports no work, the
// run ends, or deadline passes.
func (r *Runtime) holdAfterPrompt(deadline time.Time) {
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return
	}
	r.mu.Lock()
	if r.settled || r.steers > 0 {
		r.mu.Unlock()
		return
	}
	select {
	case <-r.steerStart:
	default:
	}
	r.holdingAfterPrompt = true
	notify := r.isBackgroundOnlyLocked()
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.holdingAfterPrompt = false
		r.mu.Unlock()
	}()
	if r.callbacks.TextEnd != nil {
		r.callbacks.TextEnd()
	}
	if notify && r.callbacks.BackgroundOnly != nil {
		r.callbacks.BackgroundOnly()
	}

	limit := time.NewTimer(remaining)
	defer limit.Stop()
	poll := time.NewTicker(backgroundHoldPoll)
	defer poll.Stop()
	for r.config.HoldAfterPrompt() {
		select {
		case <-r.ctx.Done():
			return
		case <-limit.C:
			return
		case <-r.steerStart:
			return
		case <-poll.C:
		}
	}
}

func (r *Runtime) nextPrompt() (string, bool) {
	for {
		r.mu.Lock()
		if r.settled {
			r.mu.Unlock()
			return "", false
		}
		if len(r.queued) > 0 {
			text := r.queued[0]
			r.queued = r.queued[1:]
			r.promptActive = true
			r.mu.Unlock()
			return text, true
		}

		if r.closing && r.unanswered == 0 {
			r.mu.Unlock()
			r.complete("completed", nil)
			return "", false
		}
		r.mu.Unlock()

		select {
		case <-r.ctx.Done():
			return "", false
		case <-r.wake:
		}
	}
}

func (r *Runtime) cancelSession(ctx context.Context, sessionID string) error {
	return r.conn.Cancel(ctx, acpsdk.CancelNotification{SessionId: acpsdk.SessionId(sessionID)})
}

func (r *Runtime) signal() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

func (r *Runtime) beginRequest() *requestWait {
	wait := &requestWait{done: make(chan struct{})}
	r.mu.Lock()
	r.request = wait
	r.mu.Unlock()
	return wait
}

func (r *Runtime) endRequest(wait *requestWait) {
	r.mu.Lock()
	if r.request == wait {
		r.request = nil
	}
	r.mu.Unlock()
	close(wait.done)
}

func (r *Runtime) observeClientWrite(data []byte) {
	var message struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	if json.Unmarshal(data, &message) != nil || message.Method == "" || !hasJSONRPCID(message.ID) {
		return
	}
	r.startOnce.Do(func() { close(r.startReady) })
	r.mu.Lock()

	if message.Method == acpsdk.AgentMethodSessionPrompt && r.promptActive {
		r.promptSent = true
		r.releaseSteerWaitLocked()
	}
	if r.request != nil && r.request.id == "" {
		r.request.id = strings.TrimSpace(string(message.ID))
	}
	r.mu.Unlock()
}

func (r *Runtime) responseWait(id json.RawMessage, method string) *requestWait {
	if method != "" || !hasJSONRPCID(id) {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.request == nil || r.request.id != strings.TrimSpace(string(id)) {
		return nil
	}
	return r.request
}

func hasJSONRPCID(id json.RawMessage) bool {
	value := strings.TrimSpace(string(id))
	return value != "" && value != "null"
}

// advertisedAuthMethod returns want when the agent offers it, and "" when it
// does not or want is empty.
func advertisedAuthMethod(methods []acpsdk.AuthMethod, want string) string {
	if want == "" {
		return ""
	}
	for _, method := range methods {
		var id string
		switch {
		case method.Agent != nil:
			id = string(method.Agent.Id)
		case method.Terminal != nil:
			id = string(method.Terminal.Id)
		}
		if id == want {
			return id
		}
	}
	return ""
}

// signIn sends authenticate with the configured method and completes.
func (r *Runtime) signIn(methods []acpsdk.AuthMethod) {
	method := advertisedAuthMethod(methods, r.config.AuthMethod)
	if method == "" {
		r.fail(fmt.Errorf("%s ACP agent does not offer the sign-in method %q", r.config.Agent, r.config.AuthMethod))
		return
	}
	err, wait := r.authenticate(method)
	defer r.endRequest(wait)
	if err != nil {
		if !r.Completed() {
			r.fail(fmt.Errorf("%s ACP sign-in: %s", r.config.Agent, requestErrorMessage(err)))
		}
		return
	}
	r.complete("completed", nil)
}

// signOut sends logout and completes.
func (r *Runtime) signOut(advertised bool) {
	if !advertised {
		r.fail(fmt.Errorf("%s ACP agent cannot sign out", r.config.Agent))
		return
	}
	wait := r.beginRequest()
	_, err := r.conn.Logout(r.ctx, acpsdk.LogoutRequest{})
	defer r.endRequest(wait)
	if err != nil {
		if !r.Completed() {
			r.fail(fmt.Errorf("%s ACP sign-out: %s", r.config.Agent, requestErrorMessage(err)))
		}
		return
	}
	r.complete("completed", nil)
}

func modelConfigID(options []acpsdk.SessionConfigOption) (acpsdk.SessionConfigId, bool) {
	for _, option := range options {
		if option.Select == nil {
			continue
		}
		if option.Select.Category != nil && string(*option.Select.Category) == "model" {
			return option.Select.Id, true
		}
		if strings.EqualFold(string(option.Select.Id), "model") {
			return option.Select.Id, true
		}
	}
	return "", false
}

func requestErrorMessage(err error) string {
	var requestErr *acpsdk.RequestError
	if errors.As(err, &requestErr) && requestErr.Message != "" {
		return requestErr.Message
	}
	return err.Error()
}

// SessionUpdate projects typed ACP notifications into a3 stream events.
func (r *Runtime) SessionUpdate(_ context.Context, notification acpsdk.SessionNotification) error {
	r.mu.Lock()
	loading := r.loading
	settled := r.settled
	unanswered := r.unanswered
	r.mu.Unlock()
	update := notification.Update
	if commands := update.AvailableCommandsUpdate; commands != nil {
		r.mu.Lock()
		r.goalCommandSession = string(notification.SessionId)
		r.goalCommandOffered = false
		for _, command := range commands.AvailableCommands {
			if command.Name == "goal" {
				r.goalCommandOffered = true
			}
		}
		r.mu.Unlock()
	}
	// A reply ends with usage_update, which can arrive after the prompt settles.
	if usage := update.UsageUpdate; usage != nil && !loading {
		if !settled {
			r.NoteProgress()
		}
		if r.callbacks.ContextUsage != nil {
			r.callbacks.ContextUsage(providers.ContextUsage{Used: int(usage.Used), Limit: int(usage.Size)})
		}
		return nil
	}
	if loading || settled {
		return nil
	}
	r.NoteProgress()

	switch {
	// While a pending question call waits, Antigravity writes its questions as the reply,
	// which the question interaction already shows.
	case update.AgentMessageChunk != nil && unanswered > 0:
	case update.AgentMessageChunk != nil:
		chunk := update.AgentMessageChunk
		if text := contentBlockText(chunk.Content); text != "" && r.callbacks.Text != nil {
			messageID := ""
			if chunk.MessageId != nil {
				messageID = string(*chunk.MessageId)
			}
			r.callbacks.Text(Text{ID: messageID, Delta: text})
		}
	case update.AgentThoughtChunk != nil:
		if text := contentBlockText(update.AgentThoughtChunk.Content); text != "" && r.callbacks.Reasoning != nil {
			r.callbacks.Reasoning(Text{ID: "thought", Delta: text})
		} else if text != "" {
			r.trackActivity(Activity{
				ID: "thought", Kind: "reasoning", Status: "running", Label: "Reasoning", Detail: boundedDetail(text),
			})
		}
	case update.ToolCall != nil:
		toolCall := update.ToolCall
		if toolCall.ToolCallId == "" {
			return nil
		}
		id := string(toolCall.ToolCallId)
		call := r.rememberToolCall(id, string(toolCall.Kind), toolCall.Title)
		rawInput := toolValue(toolCall.RawInput)
		rawOutput := toolValue(toolCall.RawOutput)
		r.rememberToolInput(id, rawInput, toolCall.Locations)
		output := toolCallOutputText(toolCall.Content, rawOutput)
		r.observeBackgroundTask(id, call.Label, rawInput, output)
		call = r.refineManageTask(id, call, rawInput, toolCall.Meta)
		resolvedStatus := r.resolveToolCallStatus(id, call.Kind, string(toolCall.Status), rawOutput)
		r.trackActivity(Activity{
			ID:     id,
			Kind:   call.Kind,
			Status: resolvedStatus,
			Label:  call.Label,
			Detail: boundedDetail(cmp.Or(output, rawInputDetail(rawInput))),
			Tool:   r.activityTool(id, call, rawInput),
		})
		r.followProposedPlan(id, rawInput, string(toolCall.Status))
		r.followQuestionCall(id, call.Label, rawInput, string(toolCall.Status))
	case update.ToolCallUpdate != nil:
		toolCall := update.ToolCallUpdate
		if toolCall.ToolCallId == "" {
			return nil
		}
		id := string(toolCall.ToolCallId)
		kind, _ := toolCall.Kind.Value()
		label, _ := toolCall.Title.Value()
		state, _ := toolCall.Status.Value()
		status := string(state)
		input, _ := toolCall.RawInput.Value()
		result, _ := toolCall.RawOutput.Value()
		rawInput, rawOutput := toolValue(input), toolValue(result)
		locations, _ := toolCall.Locations.Value()
		content, _ := toolCall.Content.Value()
		meta, _ := toolCall.Meta.Value()
		call := r.rememberToolCall(id, string(kind), label)
		r.rememberToolInput(id, rawInput, locations)
		output := toolCallOutputText(content, rawOutput)
		r.observeBackgroundTask(id, call.Label, rawInput, output)
		call = r.refineManageTask(id, call, rawInput, meta)
		resolvedStatus := r.resolveToolCallStatus(id, call.Kind, status, rawOutput)
		r.trackActivity(Activity{
			ID:     id,
			Kind:   call.Kind,
			Status: resolvedStatus,
			Label:  call.Label,
			Detail: boundedDetail(cmp.Or(output, rawInputDetail(rawInput))),
			Tool:   r.activityTool(id, call, rawInput),
		})
		r.followProposedPlan(id, rawInput, status)
		r.followQuestionCall(id, call.Label, rawInput, status)
	case update.Plan != nil:
		var labels []string
		var steps []providers.TaskStep
		for _, entry := range update.Plan.Entries {
			labels = append(labels, entry.Content)
			if state, ok := providers.TaskStatus(string(entry.Status)); ok {
				steps = append(steps, providers.TaskStep{Text: entry.Content, Status: state})
			}
		}
		label := ""
		if len(labels) > 0 {
			label = labels[0]
		}
		r.trackActivity(Activity{ID: "plan", Kind: "plan", Status: "running", Label: label, Detail: strings.Join(labels, ", "), Steps: steps})

	}
	return nil
}

func contentBlockText(content acpsdk.ContentBlock) string {
	if content.Text == nil {
		return ""
	}
	return content.Text.Text
}

// activityKind maps an ACP tool-call kind onto a3's neutral activity kinds.
func activityKind(kind string) string {
	switch kind {
	case "execute":
		return "command"
	case "edit", "delete", "move":
		return "file-change"
	case "fetch":
		return "web-search"
	case "think":
		return "reasoning"
	default:
		return "tool"
	}
}

func activityStatus(status string) string {
	switch status {
	case "completed":
		return "completed"
	case "failed":
		return "failed"
	default:
		return "running"
	}
}

// resolveToolCallStatus retains any integer exit code across partial updates
// and maps a completed execute call with a non-zero exit code to failed,
// clearing per-call caches once the call reaches a terminal status.
func (r *Runtime) resolveToolCallStatus(id, kind, rawStatus string, rawOutput any) string {
	code, hasCode := rawOutputExitCode(rawOutput)
	status := activityStatus(rawStatus)
	r.mu.Lock()
	if hasCode {
		if r.toolExitCodes == nil {
			r.toolExitCodes = make(map[string]int)
		}
		r.toolExitCodes[id] = code
	} else if cached, ok := r.toolExitCodes[id]; ok {
		code, hasCode = cached, true
	}
	if kind == "command" && status == "completed" {
		if hasCode && code != 0 {
			status = "failed"
		} else if !hasCode && r.toolCalls[id].Status == "failed" {
			status = "failed"
		}
	}
	if call, ok := r.toolCalls[id]; ok {
		call.Status = status
		r.toolCalls[id] = call
	}
	if status != "running" {
		delete(r.toolExitCodes, id)
		delete(r.toolInputs, id)
	}
	r.mu.Unlock()
	return status
}

func rawOutputExitCode(raw any) (int, bool) {
	output, ok := raw.(map[string]any)
	if !ok {
		return 0, false
	}
	for _, key := range []string{"exit_code", "exitCode"} {
		switch value := output[key].(type) {
		case float64:
			if !math.IsNaN(value) && !math.IsInf(value, 0) && math.Trunc(value) == value {
				return int(value), true
			}
		case int:
			return value, true
		case int64:
			return int(value), true
		case json.Number:
			if parsed, err := value.Int64(); err == nil {
				return int(parsed), true
			}
		}
	}
	return 0, false
}

// followProposedPlan keeps the plan of a Cursor createPlan call and adds it
// to the reply when the call completes. Cursor's plan mode writes its plan
// with that tool, not as message text, so without it the reply is empty.
func (r *Runtime) followProposedPlan(id string, rawInput any, status string) {
	r.mu.Lock()
	if plan := cursorPlanText(rawInput); plan != "" {
		if r.plans == nil {
			r.plans = make(map[string]string)
		}
		r.plans[id] = plan
	}
	plan, ok := r.plans[id]
	done := status == string(acpsdk.ToolCallStatusCompleted) || status == string(acpsdk.ToolCallStatusFailed)
	if done {
		delete(r.plans, id)
	}
	r.mu.Unlock()
	if ok && status == string(acpsdk.ToolCallStatusCompleted) && r.callbacks.Text != nil {
		r.callbacks.Text(Text{ID: "plan:" + id, Delta: plan})
	}
}

// cursorPlanText reads the plan from a createPlan call's raw input. Cursor
// streams the input as it grows, and the plan starts with a "---" line.
func cursorPlanText(raw any) string {
	input, ok := raw.(map[string]any)
	if !ok || input["_toolName"] != "createPlan" {
		return ""
	}
	plan, _ := input["plan"].(string)
	return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(plan), "---"))
}

func rawInputDetail(raw any) string {
	if raw == nil {
		return ""
	}
	encoded, err := json.Marshal(raw)
	if err != nil || string(encoded) == "null" {
		return ""
	}
	return string(encoded)
}

func boundedDetail(detail string) string {
	if len(detail) <= maxActivityDetailBytes {
		return detail
	}
	end := maxActivityDetailBytes
	for end > 0 && !utf8.ValidString(detail[:end]) {
		end--
	}
	return detail[:end] + "…"
}

// rememberToolCall resolves a tool call's kind, label and ACP tool kind.
// ACP tool_call_update records carry only what changed, so later updates
// inherit them from the opening tool_call record.
func (r *Runtime) rememberToolCall(id, toolKind, title string) Activity {
	r.mu.Lock()
	defer r.mu.Unlock()
	remembered := r.toolCalls[id]
	call := Activity{Kind: remembered.Kind, Status: remembered.Status, Label: title, Tool: remembered.Tool}
	if toolKind != "" {
		call.Kind, call.Tool = activityKind(toolKind), toolKind
	}
	if call.Kind == "" {
		call.Kind = activityKind("")
	}
	if call.Label == "" {
		call.Label = remembered.Label
	}
	r.toolCalls[id] = call
	return call
}

func (r *Runtime) trackActivity(event Activity) {
	r.mu.Lock()
	if r.settled {
		r.mu.Unlock()
		return
	}
	if event.Status == "running" {
		r.active[event.ID] = event
	} else {
		delete(r.active, event.ID)
	}
	r.mu.Unlock()
	if r.callbacks.Activity != nil {
		r.callbacks.Activity(event)
	}
}

// complete settles the run exactly once: it terminalizes open activities,
// cancels pending permissions, and closes both sides of the ACP transport.
func (r *Runtime) complete(status string, err error) bool {
	r.mu.Lock()
	if r.settled {
		r.mu.Unlock()
		return false
	}
	r.settled = true
	r.closing = true
	r.queued = nil
	r.releaseSteerWaitLocked()
	ids := make([]string, 0, len(r.active))
	for id := range r.active {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	open := make([]Activity, 0, len(ids))
	for _, id := range ids {
		open = append(open, r.active[id])
	}
	r.active = make(map[string]Activity)
	r.toolInputs = nil
	r.toolExitCodes = nil
	permissions := make([]*permissionRequest, 0, len(r.permissions))
	for _, permission := range r.permissions {
		permissions = append(permissions, permission)
	}
	r.permissions = make(map[string]*permissionRequest)

	questions := make([]*questionPrompt, 0, len(r.questions))
	for _, question := range r.questions {
		questions = append(questions, question)
	}
	r.questions = nil
	r.mu.Unlock()

	r.endGoalPrompt()
	r.cancel()
	if closeErr := r.agentOutput.Close(); closeErr != nil && err == nil && !errors.Is(closeErr, io.ErrClosedPipe) {
		err = fmt.Errorf("close %s ACP output adapter: %w", r.config.Agent, closeErr)
	}
	terminal := terminalStatus(status)
	for _, event := range open {
		event.Status = terminal
		if r.callbacks.Activity != nil {
			r.callbacks.Activity(event)
		}
	}
	for _, permission := range permissions {
		permission.resolveExternally()
	}
	for _, question := range questions {
		question.resolveExternally()
	}
	if closeErr := r.stdin.Close(); closeErr != nil && err == nil && !errors.Is(closeErr, io.ErrClosedPipe) {
		err = fmt.Errorf("close %s ACP input: %w", r.config.Agent, closeErr)
	}
	if r.callbacks.Complete != nil {
		r.callbacks.Complete(Completion{Status: terminal, Err: err})
	}
	return true
}

func terminalStatus(status string) string {
	switch status {
	case "stopped", "failed":
		return status
	default:
		return "completed"
	}
}

func (r *Runtime) fail(err error) {
	if err == nil {
		return
	}
	if !r.complete("failed", err) {
		return
	}
	if r.callbacks.Error != nil {
		r.callbacks.Error(err)
	}
}

// Methods below satisfy acpsdk.Client. a3 deliberately advertises no client-
// side filesystem or terminal delegation.
func (r *Runtime) ReadTextFile(context.Context, acpsdk.ReadTextFileRequest) (acpsdk.ReadTextFileResponse, error) {
	return acpsdk.ReadTextFileResponse{}, acpsdk.NewMethodNotFound(acpsdk.ClientMethodFsReadTextFile)
}

func (r *Runtime) WriteTextFile(context.Context, acpsdk.WriteTextFileRequest) (acpsdk.WriteTextFileResponse, error) {
	return acpsdk.WriteTextFileResponse{}, acpsdk.NewMethodNotFound(acpsdk.ClientMethodFsWriteTextFile)
}

func (r *Runtime) CreateTerminal(context.Context, acpsdk.CreateTerminalRequest) (acpsdk.CreateTerminalResponse, error) {
	return acpsdk.CreateTerminalResponse{}, acpsdk.NewMethodNotFound(acpsdk.ClientMethodTerminalCreate)
}

func (r *Runtime) KillTerminal(context.Context, acpsdk.KillTerminalRequest) (acpsdk.KillTerminalResponse, error) {
	return acpsdk.KillTerminalResponse{}, acpsdk.NewMethodNotFound(acpsdk.ClientMethodTerminalKill)
}

func (r *Runtime) TerminalOutput(context.Context, acpsdk.TerminalOutputRequest) (acpsdk.TerminalOutputResponse, error) {
	return acpsdk.TerminalOutputResponse{}, acpsdk.NewMethodNotFound(acpsdk.ClientMethodTerminalOutput)
}

func (r *Runtime) ReleaseTerminal(context.Context, acpsdk.ReleaseTerminalRequest) (acpsdk.ReleaseTerminalResponse, error) {
	return acpsdk.ReleaseTerminalResponse{}, acpsdk.NewMethodNotFound(acpsdk.ClientMethodTerminalRelease)
}

func (r *Runtime) WaitForTerminalExit(context.Context, acpsdk.WaitForTerminalExitRequest) (acpsdk.WaitForTerminalExitResponse, error) {
	return acpsdk.WaitForTerminalExitResponse{}, acpsdk.NewMethodNotFound(acpsdk.ClientMethodTerminalWaitForExit)
}

type lockedWriteCloser struct {
	mu       sync.Mutex
	writer   io.WriteCloser
	observe  func([]byte)
	isClosed bool
}

func (w *lockedWriteCloser) Write(data []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.isClosed {
		return 0, io.ErrClosedPipe
	}
	if w.observe != nil {
		w.observe(data)
	}
	return w.writer.Write(data)
}

func (w *lockedWriteCloser) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.isClosed {
		return nil
	}
	w.isClosed = true
	return w.writer.Close()
}

func (w *lockedWriteCloser) closed() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.isClosed
}

// a3 does not advertise elicitation support, so agents should not send these.
func (r *Runtime) CreateElicitation(context.Context, acpsdk.CreateElicitationRequest) (acpsdk.CreateElicitationResponse, error) {
	return acpsdk.CreateElicitationResponse{}, acpsdk.NewMethodNotFound(acpsdk.ClientMethodElicitationCreate)
}

func (r *Runtime) CompleteElicitation(context.Context, acpsdk.CompleteElicitationNotification) error {
	return nil
}

// selectValues lists the values of a select option, grouped or not.
func selectValues(options acpsdk.SessionConfigSelectOptions) []string {
	var values []string
	if options.Ungrouped != nil {
		for _, option := range *options.Ungrouped {
			values = append(values, string(option.Value))
		}
	}
	if options.Grouped != nil {
		for _, group := range *options.Grouped {
			for _, option := range group.Options {
				values = append(values, string(option.Value))
			}
		}
	}
	return values
}

// toolValue decodes optional tool data into the maps, strings and numbers
// used by the provider. Missing or malformed details convey no information.
func toolValue(raw json.RawMessage) any {
	if len(raw) == 0 {
		return nil
	}
	// A large number in unrelated metadata must not hide a command from
	// the permission checks.
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil
	}
	return value
}
