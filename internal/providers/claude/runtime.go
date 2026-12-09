package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
)

type RuntimeConfig struct {
	Prompt string
}

type Choice struct {
	ID               string
	Label            string
	Description      string
	PermissionEffect string
}

type Response struct {
	ChoiceIDs []string
	Text      string
	Cancel    bool
}

type Interaction struct {
	ID        string
	ThreadID  string
	Kind      string
	Title     string
	Prompt    string
	Choices   []Choice
	AllowText bool
	Multiple  bool
	Secret    bool
	Respond   func(context.Context, Response) error
	Canceled  <-chan struct{}
}

type RuntimeCallbacks struct {
	Interaction func(Interaction)
	Error       func(error)
}

type permissionRequest struct {
	input      map[string]any
	responding bool
	canceled   chan struct{}
}

type Runtime struct {
	stdin     io.WriteCloser
	config    RuntimeConfig
	callbacks RuntimeCallbacks

	writeMu         sync.Mutex
	mu              sync.Mutex
	started         bool
	ready           bool
	closing         bool
	closed          bool
	active          int
	settled         bool
	pending         map[string]*permissionRequest
	queued          []string
	reportsProgress bool
	steers          map[string]*steer
}

func NewRuntime(stdin io.WriteCloser, config RuntimeConfig, callbacks RuntimeCallbacks) *Runtime {
	if callbacks.Interaction == nil {
		callbacks.Interaction = func(Interaction) {}
	}
	if callbacks.Error == nil {
		callbacks.Error = func(error) {}
	}
	return &Runtime{
		stdin: stdin, config: config, callbacks: callbacks,
		pending: make(map[string]*permissionRequest),
	}
}

func (r *Runtime) Start() error {
	r.mu.Lock()
	if r.started {
		r.mu.Unlock()
		return nil
	}
	r.started = true
	r.mu.Unlock()

	return r.writeJSON(map[string]any{
		"type":       "control_request",
		"request_id": "a3-initialize",
		"request": map[string]any{
			"subtype": "initialize",
			"hooks":   nil,
		},
	})
}

func (r *Runtime) HandleLine(line string) {
	var envelope struct {
		CommandUUID      string   `json:"command_uuid"`
		State            string   `json:"state"`
		UserMessageUUIDs []string `json:"user_message_uuids"`
		Type             string   `json:"type"`
		RequestID        string   `json:"request_id"`
		Response         struct {
			Subtype   string `json:"subtype"`
			RequestID string `json:"request_id"`
			Error     string `json:"error"`
		} `json:"response"`
		Request struct {
			Subtype               string         `json:"subtype"`
			ToolName              string         `json:"tool_name"`
			Input                 map[string]any `json:"input"`
			AgentID               string         `json:"agent_id"`
			Title                 string         `json:"title"`
			DisplayName           string         `json:"display_name"`
			Description           string         `json:"description"`
			DecisionReason        string         `json:"decision_reason"`
			BlockedPath           string         `json:"blocked_path"`
			PermissionSuggestions []any          `json:"permission_suggestions"`
		} `json:"request"`
	}
	if json.Unmarshal([]byte(line), &envelope) != nil {
		return
	}

	r.observePrompts(envelope.Type, envelope.CommandUUID, envelope.State, envelope.UserMessageUUIDs)
	switch envelope.Type {
	case "command_lifecycle":
		if err := r.closeIfIdle(); err != nil {
			r.callbacks.Error(fmt.Errorf("close Claude input: %w", err))
		}
	case "control_response":
		if envelope.Response.RequestID != "a3-initialize" {
			return
		}
		if envelope.Response.Subtype == "error" {
			r.callbacks.Error(errors.New("claude stream-json initialization failed"))
			return
		}
		if err := r.initialize(); err != nil {
			r.callbacks.Error(fmt.Errorf("initialize Claude input: %w", err))
			return
		}
		if err := r.closeIfIdle(); err != nil {
			r.callbacks.Error(fmt.Errorf("close Claude input: %w", err))
		}
	case "control_request":
		if envelope.Request.Subtype != "can_use_tool" || envelope.RequestID == "" {
			return
		}
		r.handlePermission(envelope.RequestID, envelope.Request.ToolName, envelope.Request.Input, envelope.Request.AgentID, envelope.Request.Title, envelope.Request.DisplayName, envelope.Request.Description, envelope.Request.DecisionReason)
	case "control_cancel_request":
		r.mu.Lock()
		pending, ok := r.pending[envelope.RequestID]
		if ok && !pending.responding {
			delete(r.pending, envelope.RequestID)
			close(pending.canceled)
		}
		r.mu.Unlock()
	case "result":
		r.mu.Lock()
		if r.active > 0 {
			r.active--
		}
		r.settled = true
		r.mu.Unlock()
		if err := r.closeIfIdle(); err != nil {
			r.callbacks.Error(fmt.Errorf("close Claude input: %w", err))
		}
	}
}

func (r *Runtime) handlePermission(id, toolName string, input map[string]any, threadID, title, displayName, description, decisionReason string) {
	if displayName == "" {
		displayName = toolName
	}
	if title == "" {
		title = firstNonEmpty(description, decisionReason)
	}
	if title == "" {
		title = "Allow " + toolName + "?"
	}

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	pending := &permissionRequest{input: input, canceled: make(chan struct{})}
	r.pending[id] = pending
	r.mu.Unlock()

	kind := "permission"
	choices := []Choice{{ID: "allow", Label: "Allow", PermissionEffect: "allow_once"}, {ID: "deny", Label: "Deny", PermissionEffect: "deny_once"}}
	if isCallerInputTool(toolName) {
		kind = "selection"
		for i := range choices {
			choices[i].PermissionEffect = ""
		}
	}
	r.callbacks.Interaction(Interaction{
		ID: id, ThreadID: threadID, Kind: kind, Title: displayName, Prompt: title,
		Choices: choices,
		Respond: func(ctx context.Context, response Response) error {
			return r.respondPermission(ctx, id, response)
		},
		Canceled: pending.canceled,
	})
}

func isCallerInputTool(toolName string) bool {
	return toolName == "AskUserQuestion"
}

func (r *Runtime) respondPermission(ctx context.Context, id string, response Response) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	r.mu.Lock()
	pending, ok := r.pending[id]
	if !ok || pending.responding {
		r.mu.Unlock()
		return fmt.Errorf("claude permission %q is no longer pending", id)
	}
	pending.responding = true
	r.mu.Unlock()

	finish := func() {
		r.mu.Lock()
		delete(r.pending, id)
		r.mu.Unlock()
	}
	var responseData map[string]any
	switch {
	case response.Cancel:
		responseData = map[string]any{"behavior": "deny", "message": "Cancelled by user", "interrupt": true}
	case len(response.ChoiceIDs) == 1 && response.ChoiceIDs[0] == "allow" && response.Text == "":
		responseData = map[string]any{"behavior": "allow", "updatedInput": pending.input}
	case len(response.ChoiceIDs) == 1 && response.ChoiceIDs[0] == "deny" && response.Text == "":
		responseData = map[string]any{"behavior": "deny", "message": "Denied by user"}
	default:
		r.mu.Lock()
		pending.responding = false
		r.mu.Unlock()
		return fmt.Errorf("invalid Claude permission response for %q", id)
	}

	err := r.writeJSON(map[string]any{
		"type": "control_response",
		"response": map[string]any{
			"subtype": "success", "request_id": id, "response": responseData,
		},
	})
	finish()
	return err
}

func (r *Runtime) Send(ctx context.Context, text string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	r.mu.Lock()
	if r.closing || r.closed {
		r.mu.Unlock()
		return errors.New("claude stream-json input is closed")
	}
	if !r.ready {
		r.queued = append(r.queued, text)
		r.settled = false
		r.mu.Unlock()
		return nil
	}
	r.active++
	r.settled = false
	r.mu.Unlock()

	err := r.writeJSON(userMessage(text))
	if err != nil {
		r.mu.Lock()
		r.active--
		r.mu.Unlock()
	}
	return err
}

func (r *Runtime) initialize() error {
	r.writeMu.Lock()
	defer r.writeMu.Unlock()

	r.mu.Lock()
	if r.ready {
		r.mu.Unlock()
		return nil
	}
	if r.closed {
		r.mu.Unlock()
		return io.ErrClosedPipe
	}
	messages := make([]string, 0, len(r.queued)+1)
	if r.config.Prompt != "" {
		messages = append(messages, r.config.Prompt)
	}
	messages = append(messages, r.queued...)
	r.queued = nil
	r.ready = true
	r.active += len(messages)
	if len(messages) > 0 {
		r.settled = false
	}
	r.mu.Unlock()

	for index, message := range messages {
		payload := userMessage(message)
		if index == 0 && r.config.Prompt != "" {
			payload["uuid"] = newMessageUUID()
		}
		if err := r.writeJSONLocked(payload); err != nil {
			r.mu.Lock()
			r.active -= len(messages) - index
			r.mu.Unlock()
			return err
		}
	}
	return nil
}

func (r *Runtime) FinishInput() error {
	r.mu.Lock()
	r.closing = true
	r.mu.Unlock()
	return r.closeIfIdle()
}

func (r *Runtime) Stop() error {
	r.mu.Lock()
	r.closing = true
	r.active = 0
	r.settled = true
	lost := r.endSteersLocked(ErrTurnSettled)
	r.mu.Unlock()
	for _, dropped := range lost {
		dropped()
	}
	return r.closeIfIdle()
}

func (r *Runtime) Completed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.settled && r.active == 0 && len(r.queued) == 0 && len(r.steers) == 0
}

func (r *Runtime) closeIfIdle() error {
	r.mu.Lock()
	closeNow := r.ready && r.closing && r.active == 0 && len(r.steers) == 0 && !r.closed
	r.mu.Unlock()
	if !closeNow {
		return nil
	}

	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	r.mu.Lock()
	if r.closed || !r.ready || !r.closing || r.active != 0 || len(r.steers) != 0 {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	r.mu.Unlock()
	return r.stdin.Close()
}

func (r *Runtime) writeJSON(value any) error {
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	return r.writeJSONLocked(value)
}

func (r *Runtime) writeJSONLocked(value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	data = append(data, '\n')

	r.mu.Lock()
	closed := r.closed
	r.mu.Unlock()
	if closed {
		return io.ErrClosedPipe
	}
	_, err = r.stdin.Write(data)
	return err
}

func userMessage(text string) map[string]any {
	return map[string]any{
		"type":               "user",
		"session_id":         "",
		"message":            map[string]any{"role": "user", "content": text},
		"parent_tool_use_id": nil,
	}
}
