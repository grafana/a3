// Package acp owns the Agent Client Protocol JSON-RPC transport shared by every
// a3 provider whose CLI exposes an ACP agent over stdio.
//
// One Runtime drives one agent process: it performs the initialize handshake,
// creates or loads a session, sends prompts, projects session updates into
// provider-neutral text and activities, and maps permission requests into
// provider-neutral interactions. Provider packages own only their command
// construction; the protocol lives here so all ACP providers behave alike.
package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

// protocolVersion is the ACP major version a3 speaks.
const protocolVersion = 1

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

// pendingKind classifies one outstanding client request.
type pendingKind uint8

const (
	pendingInitialize pendingKind = iota + 1
	pendingAuthenticate
	pendingSession
	pendingModel
	pendingPrompt
)

// Runtime manages one ACP agent connection over stdio.
type Runtime struct {
	stdin     io.WriteCloser
	config    Config
	callbacks Callbacks

	writeMu sync.Mutex
	mu      sync.Mutex

	nextID      int64
	pending     map[int64]pendingKind
	permissions map[string]*permissionRequest

	authMethod    string
	authenticated bool
	sessionError  error

	loadSession bool
	loading     bool
	sessionID   string

	promptInFlight   bool
	queued           []string
	closing          bool
	interruptPending bool
	stdinClosed      bool
	settled          bool

	active    map[string]Activity
	toolCalls map[string]Activity
}

// NewRuntime creates an ACP runtime writing client messages to stdin.
func NewRuntime(stdin io.WriteCloser, config Config, callbacks Callbacks) *Runtime {
	return &Runtime{
		stdin:       stdin,
		config:      config,
		callbacks:   callbacks,
		pending:     make(map[int64]pendingKind),
		permissions: make(map[string]*permissionRequest),
		active:      make(map[string]Activity),
		toolCalls:   make(map[string]Activity),
	}
}

// Start begins the mandatory initialize handshake.
func (r *Runtime) Start() error {
	return r.request(pendingInitialize, "initialize", map[string]any{
		"protocolVersion": protocolVersion,
		"clientCapabilities": map[string]any{
			// a3 keeps the provider inside its own subprocess boundary, so it
			// offers no client-side filesystem or terminal delegation.
			"fs":       map[string]any{"readTextFile": false, "writeTextFile": false},
			"terminal": false,
		},
	})
}

// HandleLine consumes one ACP JSON-RPC record from agent stdout.
func (r *Runtime) HandleLine(line string) {
	if strings.TrimSpace(line) == "" {
		return
	}
	var message rpcMessage
	if err := json.Unmarshal([]byte(line), &message); err != nil {
		r.fail(fmt.Errorf("decode %s ACP JSON-RPC: %w", r.config.Agent, err))
		return
	}
	switch {
	case message.Method != "" && hasID(message.ID):
		r.handleAgentRequest(message.ID, message.Method, message.Params)
	case message.Method != "":
		r.handleNotification(message.Method, message.Params)
	case hasID(message.ID):
		r.handleResponse(message.ID, message.Result, message.Error)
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
	if r.settled || r.closing || r.stdinClosed {
		r.mu.Unlock()
		return fmt.Errorf("%s ACP input is closed", r.config.Agent)
	}
	r.queued = append(r.queued, text)
	r.mu.Unlock()
	return r.advance()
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
	if r.settled || r.stdinClosed {
		r.mu.Unlock()
		return nil
	}
	if r.sessionID == "" {
		r.interruptPending = true
		r.mu.Unlock()
		return nil
	}
	sessionID := r.sessionID
	r.mu.Unlock()
	return r.cancelSession(sessionID)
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
	return r.advance()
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
	inFlight := r.promptInFlight
	r.mu.Unlock()

	var cancelErr error
	if sessionID != "" && inFlight {
		cancelErr = r.cancelSession(sessionID)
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

func (r *Runtime) handleResponse(id json.RawMessage, result json.RawMessage, rpcErr *rpcError) {
	requestID, ok := numericID(id)
	if !ok {
		return
	}
	r.mu.Lock()
	kind, known := r.pending[requestID]
	delete(r.pending, requestID)
	r.mu.Unlock()
	if !known {
		return
	}

	if rpcErr != nil {
		r.handleRequestFailure(kind, rpcErr)
		return
	}
	switch kind {
	case pendingInitialize:
		r.handleInitialized(result)
	case pendingAuthenticate:
		r.mu.Lock()
		r.authenticated = true
		r.mu.Unlock()
		r.openSession()
	case pendingSession:
		r.handleSessionOpened(result)
	case pendingModel:
		if err := r.advance(); err != nil {
			r.fail(err)
		}
	case pendingPrompt:
		r.handlePromptResult(result)
	}
}

// handleRequestFailure fails the run, except that a rejected session request
// retries once behind the agent's own authentication method.
func (r *Runtime) handleRequestFailure(kind pendingKind, rpcErr *rpcError) {
	switch kind {
	case pendingSession:
		r.mu.Lock()
		method := r.authMethod
		retry := method != "" && !r.authenticated
		if retry {
			r.sessionError = fmt.Errorf("%s ACP session: %s", r.config.Agent, rpcErr.Message)
		}
		r.mu.Unlock()
		if !retry {
			r.fail(fmt.Errorf("%s ACP session: %s", r.config.Agent, rpcErr.Message))
			return
		}
		if err := r.request(pendingAuthenticate, "authenticate", map[string]any{"methodId": method}); err != nil {
			r.fail(fmt.Errorf("write %s ACP authenticate: %w", r.config.Agent, err))
		}
	case pendingAuthenticate:
		// Report why the session was refused rather than how authentication failed.
		r.mu.Lock()
		sessionErr := r.sessionError
		r.mu.Unlock()
		if sessionErr == nil {
			sessionErr = fmt.Errorf("%s ACP authenticate: %s", r.config.Agent, rpcErr.Message)
		}
		r.fail(sessionErr)
	case pendingModel:
		r.fail(fmt.Errorf("%s cannot select model %q: %s", r.config.Agent, r.config.Model, rpcErr.Message))
	case pendingPrompt:
		r.fail(fmt.Errorf("%s ACP prompt: %s", r.config.Agent, rpcErr.Message))
	default:
		r.fail(fmt.Errorf("%s ACP initialize: %s", r.config.Agent, rpcErr.Message))
	}
}

func (r *Runtime) handleInitialized(result json.RawMessage) {
	var response struct {
		AgentCapabilities struct {
			LoadSession bool `json:"loadSession"`
		} `json:"agentCapabilities"`
		AuthMethods []struct {
			ID string `json:"id"`
		} `json:"authMethods"`
	}
	if err := json.Unmarshal(result, &response); err != nil {
		r.fail(fmt.Errorf("decode %s ACP initialize result: %w", r.config.Agent, err))
		return
	}
	r.mu.Lock()
	r.loadSession = response.AgentCapabilities.LoadSession
	if len(response.AuthMethods) > 0 {
		r.authMethod = response.AuthMethods[0].ID
	}
	r.mu.Unlock()
	r.openSession()
}

func (r *Runtime) openSession() {
	r.mu.Lock()
	if r.settled || r.stdinClosed {
		r.mu.Unlock()
		return
	}
	method := "session/new"
	params := map[string]any{"cwd": r.config.Workdir, "mcpServers": []any{}}
	if r.config.Session != "" && r.loadSession {
		method = "session/load"
		params["sessionId"] = r.config.Session
		// session/load replays the whole conversation before it returns. Hold
		// replayed updates back so resumed work does not restate old content.
		r.loading = true
	}
	r.mu.Unlock()

	if err := r.request(pendingSession, method, params); err != nil {
		r.fail(fmt.Errorf("write %s ACP %s: %w", r.config.Agent, method, err))
	}
}

func (r *Runtime) handleSessionOpened(result json.RawMessage) {
	var response struct {
		SessionID string `json:"sessionId"`
	}
	if len(result) > 0 && string(result) != "null" {
		if err := json.Unmarshal(result, &response); err != nil {
			r.fail(fmt.Errorf("decode %s ACP session result: %w", r.config.Agent, err))
			return
		}
	}
	sessionID := response.SessionID
	if sessionID == "" {
		sessionID = r.config.Session
	}
	if sessionID == "" {
		r.fail(fmt.Errorf("%s ACP session: missing session id", r.config.Agent))
		return
	}

	r.mu.Lock()
	r.sessionID = sessionID
	r.loading = false
	interrupt := r.interruptPending
	r.interruptPending = false
	r.mu.Unlock()

	if r.callbacks.Continuation != nil {
		if err := r.callbacks.Continuation(sessionID); err != nil {
			r.fail(fmt.Errorf("capture %s session: %w", r.config.Agent, err))
			return
		}
	}
	if interrupt {
		if err := r.cancelSession(sessionID); err != nil {
			r.fail(fmt.Errorf("write %s ACP session/cancel: %w", r.config.Agent, err))
			return
		}
	}
	if r.config.Model != "" {
		if err := r.request(pendingModel, "session/set_model", map[string]any{
			"sessionId": sessionID, "modelId": r.config.Model,
		}); err != nil {
			r.fail(fmt.Errorf("write %s ACP session/set_model: %w", r.config.Agent, err))
		}
		return
	}
	if err := r.advance(); err != nil {
		r.fail(err)
	}
}

func (r *Runtime) handlePromptResult(result json.RawMessage) {
	var response struct {
		StopReason string `json:"stopReason"`
	}
	if len(result) > 0 && string(result) != "null" {
		if err := json.Unmarshal(result, &response); err != nil {
			r.fail(fmt.Errorf("decode %s ACP prompt result: %w", r.config.Agent, err))
			return
		}
	}
	r.mu.Lock()
	r.promptInFlight = false
	r.mu.Unlock()

	if response.StopReason == "cancelled" {
		r.complete("stopped", nil)
		return
	}
	if err := r.advance(); err != nil {
		r.fail(err)
	}
}

// advance sends the next queued prompt, or settles the run when input has
// finished and no prompt work remains.
func (r *Runtime) advance() error {
	r.mu.Lock()
	if r.settled || r.sessionID == "" || r.promptInFlight {
		r.mu.Unlock()
		return nil
	}
	if _, waiting := r.pendingKindLocked(pendingModel); waiting {
		r.mu.Unlock()
		return nil
	}
	if r.config.Prompt != "" {
		prompt := r.config.Prompt
		r.config.Prompt = ""
		r.promptInFlight = true
		sessionID := r.sessionID
		r.mu.Unlock()
		return r.sendPrompt(sessionID, prompt)
	}
	if len(r.queued) > 0 {
		prompt := r.queued[0]
		r.queued = r.queued[1:]
		r.promptInFlight = true
		sessionID := r.sessionID
		r.mu.Unlock()
		return r.sendPrompt(sessionID, prompt)
	}
	closing := r.closing
	r.mu.Unlock()
	if closing {
		r.complete("completed", nil)
	}
	return nil
}

func (r *Runtime) pendingKindLocked(kind pendingKind) (int64, bool) {
	for id, pending := range r.pending {
		if pending == kind {
			return id, true
		}
	}
	return 0, false
}

func (r *Runtime) sendPrompt(sessionID, text string) error {
	err := r.request(pendingPrompt, "session/prompt", map[string]any{
		"sessionId": sessionID,
		"prompt":    []any{map[string]any{"type": "text", "text": text}},
	})
	if err != nil {
		r.mu.Lock()
		r.promptInFlight = false
		r.mu.Unlock()
		return fmt.Errorf("write %s ACP session/prompt: %w", r.config.Agent, err)
	}
	return nil
}

func (r *Runtime) cancelSession(sessionID string) error {
	return r.notify("session/cancel", map[string]any{"sessionId": sessionID})
}

func (r *Runtime) handleNotification(method string, params json.RawMessage) {
	if method != "session/update" {
		return
	}
	r.mu.Lock()
	loading := r.loading
	r.mu.Unlock()
	if loading {
		return
	}

	var event struct {
		Update struct {
			SessionUpdate string          `json:"sessionUpdate"`
			MessageID     string          `json:"messageId"`
			Content       contentBlock    `json:"content"`
			ToolCallID    string          `json:"toolCallId"`
			Title         string          `json:"title"`
			Kind          string          `json:"kind"`
			Status        string          `json:"status"`
			RawInput      json.RawMessage `json:"rawInput"`
			Entries       []struct {
				Content string `json:"content"`
				Status  string `json:"status"`
			} `json:"entries"`
		} `json:"update"`
	}
	if json.Unmarshal(params, &event) != nil {
		return
	}

	update := event.Update
	switch update.SessionUpdate {
	case "agent_message_chunk":
		if text := update.Content.text(); text != "" && r.callbacks.Text != nil {
			r.callbacks.Text(Text{ID: update.MessageID, Delta: text})
		}
	case "agent_thought_chunk":
		if text := update.Content.text(); text != "" {
			r.trackActivity(Activity{
				ID: "thought", Kind: "reasoning", Status: "running", Label: "Reasoning", Detail: boundedDetail(text),
			})
		}
	case "tool_call", "tool_call_update":
		if update.ToolCallID == "" {
			return
		}
		kind, label := r.rememberToolCall(update.ToolCallID, update.Kind, update.Title)
		r.trackActivity(Activity{
			ID:     update.ToolCallID,
			Kind:   kind,
			Status: activityStatus(update.Status),
			Label:  label,
			Detail: boundedDetail(rawInputDetail(update.RawInput)),
		})
	case "plan":
		if len(update.Entries) == 0 {
			return
		}
		labels := make([]string, 0, len(update.Entries))
		label := update.Entries[0].Content
		for _, entry := range update.Entries {
			labels = append(labels, entry.Content)
			if entry.Status == "in_progress" {
				label = entry.Content
			}
		}
		r.trackActivity(Activity{
			ID: "plan", Kind: "plan", Status: "running", Label: label, Detail: boundedDetail(strings.Join(labels, ", ")),
		})
	}
}

// contentBlock is one ACP content block. Only text carries stream content that
// a3 projects; other block types are recorded by the agent itself.
type contentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

func (c contentBlock) text() string {
	if c.Type != "" && c.Type != "text" {
		return ""
	}
	return c.Text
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

func rawInputDetail(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	return string(raw)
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

// complete settles the run exactly once: it terminalizes open activities in
// deterministic order, cancels pending permissions, and closes agent input.
func (r *Runtime) complete(status string, err error) {
	r.mu.Lock()
	if r.settled {
		r.mu.Unlock()
		return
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
	if closeErr := r.closeStdin(); closeErr != nil && err == nil && !errors.Is(closeErr, io.ErrClosedPipe) {
		err = fmt.Errorf("close %s ACP input: %w", r.config.Agent, closeErr)
	}
	if r.callbacks.Complete != nil {
		r.callbacks.Complete(Completion{Status: terminal, Err: err})
	}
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
	r.complete("failed", err)
	if r.callbacks.Error != nil {
		r.callbacks.Error(err)
	}
}

func (r *Runtime) request(kind pendingKind, method string, params any) error {
	r.mu.Lock()
	r.nextID++
	id := r.nextID
	r.pending[id] = kind
	r.mu.Unlock()

	err := r.write(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err != nil {
		r.mu.Lock()
		delete(r.pending, id)
		r.mu.Unlock()
	}
	return err
}

func (r *Runtime) notify(method string, params any) error {
	return r.write(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

func (r *Runtime) respond(id json.RawMessage, result any) error {
	return r.write(map[string]any{"jsonrpc": "2.0", "id": rawID(id), "result": result})
}

func (r *Runtime) respondError(id json.RawMessage, code int, message string) error {
	return r.write(map[string]any{
		"jsonrpc": "2.0",
		"id":      rawID(id),
		"error":   map[string]any{"code": code, "message": message},
	})
}

func (r *Runtime) write(message any) error {
	encoded, err := json.Marshal(message)
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')

	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	r.mu.Lock()
	closed := r.stdinClosed
	r.mu.Unlock()
	if closed {
		return io.ErrClosedPipe
	}
	_, err = r.stdin.Write(encoded)
	return err
}

func (r *Runtime) closeStdin() error {
	r.mu.Lock()
	if r.stdinClosed {
		r.mu.Unlock()
		return nil
	}
	r.stdinClosed = true
	r.mu.Unlock()

	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	return r.stdin.Close()
}

type rpcMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *rpcError       `json:"error"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func hasID(id json.RawMessage) bool {
	value := strings.TrimSpace(string(id))
	return value != "" && value != "null"
}

func numericID(id json.RawMessage) (int64, bool) {
	value, err := strconv.ParseInt(strings.TrimSpace(string(id)), 10, 64)
	if err != nil {
		return 0, false
	}
	return value, true
}

// rawID preserves the agent's own request ID encoding in replies.
func rawID(id json.RawMessage) json.RawMessage {
	return append(json.RawMessage(nil), id...)
}
