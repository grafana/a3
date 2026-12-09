// Package acp adapts Agent Client Protocol agents onto a3's provider-neutral
// conversation runtime.
//
// coder/acp-go-sdk owns the ACP JSON-RPC transport and wire types. This package
// owns a3-specific session orchestration, prompt queuing, activity projection,
// interaction mapping, and process shutdown.
package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	acpsdk "github.com/coder/acp-go-sdk"
)

// maxActivityDetailBytes bounds provider detail copied into activities.
const maxActivityDetailBytes = 2048

// Config contains the provider-neutral values needed to run one ACP session.
type Config struct {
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
	Text         func(Text)
	Activity     func(Activity)
	Interaction  func(Interaction)
	Continuation func(string) error
	Complete     func(Completion)
	Error        func(error)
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

	started      bool
	request      *requestWait
	queued       []string
	closing      bool
	settled      bool
	loading      bool
	sessionID    string
	promptActive bool
	promptSent   bool
	promptReady  chan struct{}
	steers       int
	steersDone   chan struct{}
	interrupt    bool

	nextPermissionID int64
	permissions      map[string]*permissionRequest
	active           map[string]Activity
	toolCalls        map[string]Activity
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
	r.mu.Unlock()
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
	inFlight := r.promptActive || r.steers > 0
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

	sessionID, options, err, sessionWait := r.openSession(initialized.AgentCapabilities.LoadSession)
	if err != nil {
		if r.Completed() {
			r.endRequest(sessionWait)
			return
		}
		sessionErr := fmt.Errorf("%s ACP session: %s", r.config.Agent, requestErrorMessage(err))
		authMethod := firstAuthMethodID(initialized.AuthMethods)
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
		sessionID, options, err, sessionWait = r.openSession(initialized.AgentCapabilities.LoadSession)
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
	r.endRequest(sessionWait)

	if r.config.Model != "" {
		modelErr, modelWait := r.setModel(sessionID, modelConfig, r.config.Model)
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
	}

	r.runPrompts(sessionID)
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
	_, err := r.conn.Authenticate(r.ctx, acpsdk.AuthenticateRequest{MethodId: methodID})
	return err, wait
}

func (r *Runtime) openSession(loadSupported bool) (string, []acpsdk.SessionConfigOption, error, *requestWait) {
	if r.config.Session != "" && loadSupported {
		r.mu.Lock()
		r.loading = true
		r.mu.Unlock()

		wait := r.beginRequest()
		response, err := r.conn.LoadSession(r.ctx, acpsdk.LoadSessionRequest{
			SessionId:  acpsdk.SessionId(r.config.Session),
			Cwd:        r.config.Workdir,
			McpServers: []acpsdk.McpServer{},
		})
		r.mu.Lock()
		r.loading = false
		r.mu.Unlock()
		return r.config.Session, response.ConfigOptions, err, wait
	}

	wait := r.beginRequest()
	response, err := r.conn.NewSession(r.ctx, acpsdk.NewSessionRequest{
		Cwd:        r.config.Workdir,
		McpServers: []acpsdk.McpServer{},
	})
	return string(response.SessionId), response.ConfigOptions, err, wait
}

func (r *Runtime) setModel(sessionID string, configID acpsdk.SessionConfigId, model string) (error, *requestWait) {
	wait := r.beginRequest()
	_, err := r.conn.SetSessionConfigOption(r.ctx, acpsdk.SetSessionConfigOptionRequest{
		ValueId: &acpsdk.SetSessionConfigOptionValueId{
			SessionId: acpsdk.SessionId(sessionID),
			ConfigId:  configID,
			Value:     acpsdk.SessionConfigValueId(model),
		},
	})
	return err, wait
}

func (r *Runtime) runPrompts(sessionID string) {
	for {
		text, ok := r.nextPrompt()
		if !ok {
			return
		}

		wait := r.beginRequest()
		response, err := r.conn.Prompt(r.ctx, acpsdk.PromptRequest{
			SessionId: acpsdk.SessionId(sessionID),
			Prompt:    []acpsdk.ContentBlock{acpsdk.TextBlock(text)},
		})

		r.mu.Lock()
		r.promptActive = false
		r.promptSent = false
		steersDone := r.steersDone
		settled := r.settled
		closing := r.closing
		queued := len(r.queued)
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
		if closing && queued == 0 && steersDone == nil {
			r.complete("completed", nil)
			r.endRequest(wait)
			return
		}
		// Release the response reader before waiting for a later prompt response.
		r.endRequest(wait)
		if steersDone != nil {
			select {
			case <-steersDone:
			case <-r.ctx.Done():
				return
			}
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
		if r.closing {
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
		if r.promptReady != nil {
			close(r.promptReady)
			r.promptReady = nil
		}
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

func firstAuthMethodID(methods []acpsdk.AuthMethod) string {
	for _, method := range methods {
		switch {
		case method.Agent != nil:
			return method.Agent.Id
		case method.EnvVar != nil:
			return method.EnvVar.Id
		case method.Terminal != nil:
			return method.Terminal.Id
		}
	}
	return ""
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
	r.mu.Unlock()
	if loading || settled {
		return nil
	}

	update := notification.Update
	switch {
	case update.AgentMessageChunk != nil:
		chunk := update.AgentMessageChunk
		if text := contentBlockText(chunk.Content); text != "" && r.callbacks.Text != nil {
			messageID := ""
			if chunk.MessageId != nil {
				messageID = *chunk.MessageId
			}
			r.callbacks.Text(Text{ID: messageID, Delta: text})
		}
	case update.AgentThoughtChunk != nil:
		if text := contentBlockText(update.AgentThoughtChunk.Content); text != "" {
			r.trackActivity(Activity{
				ID: "thought", Kind: "reasoning", Status: "running", Label: "Reasoning", Detail: boundedDetail(text),
			})
		}
	case update.ToolCall != nil:
		toolCall := update.ToolCall
		if toolCall.ToolCallId == "" {
			return nil
		}
		kind, label := r.rememberToolCall(string(toolCall.ToolCallId), string(toolCall.Kind), toolCall.Title)
		r.trackActivity(Activity{
			ID:     string(toolCall.ToolCallId),
			Kind:   kind,
			Status: activityStatus(string(toolCall.Status)),
			Label:  label,
			Detail: boundedDetail(rawInputDetail(toolCall.RawInput)),
		})
	case update.ToolCallUpdate != nil:
		toolCall := update.ToolCallUpdate
		if toolCall.ToolCallId == "" {
			return nil
		}
		kind := ""
		if toolCall.Kind != nil {
			kind = string(*toolCall.Kind)
		}
		label := ""
		if toolCall.Title != nil {
			label = *toolCall.Title
		}
		status := ""
		if toolCall.Status != nil {
			status = string(*toolCall.Status)
		}
		kind, label = r.rememberToolCall(string(toolCall.ToolCallId), kind, label)
		r.trackActivity(Activity{
			ID:     string(toolCall.ToolCallId),
			Kind:   kind,
			Status: activityStatus(status),
			Label:  label,
			Detail: boundedDetail(rawInputDetail(toolCall.RawInput)),
		})
	case update.Plan != nil:
		entries := update.Plan.Entries
		if len(entries) == 0 {
			return nil
		}
		labels := make([]string, 0, len(entries))
		label := entries[0].Content
		for _, entry := range entries {
			labels = append(labels, entry.Content)
			if entry.Status == acpsdk.PlanEntryStatusInProgress {
				label = entry.Content
			}
		}
		r.trackActivity(Activity{
			ID: "plan", Kind: "plan", Status: "running", Label: label, Detail: boundedDetail(strings.Join(labels, ", ")),
		})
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

// rememberToolCall resolves a tool call's kind and label. ACP tool_call_update
// records carry only what changed, so later updates inherit both from the
// opening tool_call record.
func (r *Runtime) rememberToolCall(id, kind, title string) (string, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	remembered := r.toolCalls[id]
	if kind == "" {
		kind = remembered.Kind
	} else {
		kind = activityKind(kind)
	}
	if kind == "" {
		kind = activityKind("")
	}
	if title == "" {
		title = remembered.Label
	}
	r.toolCalls[id] = Activity{Kind: kind, Label: title}
	return kind, title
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
	permissions := make([]*permissionRequest, 0, len(r.permissions))
	for _, permission := range r.permissions {
		permissions = append(permissions, permission)
	}
	r.permissions = make(map[string]*permissionRequest)
	r.mu.Unlock()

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
