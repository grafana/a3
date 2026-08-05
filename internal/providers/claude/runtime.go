package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
)

// RuntimeConfig contains the values needed to start one managed Claude stream.
type RuntimeConfig struct {
	// Prompt is the initial user message sent after initialization.
	Prompt string
}

// Choice is one provider-normalized permission decision.
type Choice struct {
	// ID is the stable provider decision identifier.
	ID string
	// Label is the concise decision text presented to users.
	Label string
	// Description gives optional context about the decision.
	Description string
}

// Response is one provider-normalized interaction response.
type Response struct {
	// ChoiceIDs contains the selected provider decision identifiers.
	ChoiceIDs []string
	// Text contains a free-text answer when supported.
	Text string
	// Cancel requests a safe denial and interruption.
	Cancel bool
}

// Interaction is one provider-normalized Claude permission request.
type Interaction struct {
	// ID identifies the native control request.
	ID string
	// ThreadID identifies the Claude sub-agent that requested permission.
	ThreadID string
	// Kind classifies the provider-normalized prompt.
	Kind string
	// Title is a compact heading for the prompt.
	Title string
	// Prompt is the permission question presented to the user.
	Prompt string
	// Choices contains the supported permission decisions.
	Choices []Choice
	// AllowText reports whether Claude accepts a free-text answer.
	AllowText bool
	// Multiple reports whether several choices may be selected.
	Multiple bool
	// Secret reports whether response material must be redacted.
	Secret bool
	// Respond serializes one answer to Claude's control protocol.
	Respond func(context.Context, Response) error
}

// RuntimeCallbacks project Claude control requests into root orchestration.
type RuntimeCallbacks struct {
	// Interaction receives provider-normalized permission requests.
	Interaction func(Interaction)
	// Error receives terminal control-protocol errors.
	Error func(error)
}

// permissionRequest retains native data needed only when an answer is sent.
type permissionRequest struct {
	// input is the original tool input required by an allow response.
	input map[string]any
	// responding prevents concurrent responses from being serialized twice.
	responding bool
}

// Runtime manages Claude's bidirectional stream-json control protocol.
type Runtime struct {
	// stdin is Claude's bidirectional stream-json input.
	stdin io.WriteCloser
	// config is the immutable runtime configuration snapshot.
	config RuntimeConfig
	// callbacks project protocol state into a3.
	callbacks RuntimeCallbacks

	// writeMu serializes JSONL writes and stdin closure.
	writeMu sync.Mutex
	// mu protects all runtime lifecycle and request state below.
	mu sync.Mutex
	// started reports whether initialization was sent.
	started bool
	// ready reports whether initialization completed successfully.
	ready bool
	// closing reports that public input ownership has ended.
	closing bool
	// closed reports that stdin was physically closed.
	closed bool
	// active counts user turns awaiting a result record.
	active int
	// settled reports whether the latest user turn produced a result.
	settled bool
	// pending contains unanswered native permission requests by request ID.
	pending map[string]*permissionRequest
}

// NewRuntime creates a managed Claude stream-json runtime over stdin.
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

// Start begins Claude's control-protocol initialization handshake.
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

// HandleLine consumes one Claude stream-json record.
func (r *Runtime) HandleLine(line string) {
	var envelope struct {
		Type      string `json:"type"`
		RequestID string `json:"request_id"`
		Response  struct {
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

	switch envelope.Type {
	case "control_response":
		if envelope.Response.RequestID != "a3-initialize" {
			return
		}
		if envelope.Response.Subtype == "error" {
			r.callbacks.Error(errors.New("claude stream-json initialization failed"))
			return
		}
		r.mu.Lock()
		r.ready = true
		r.mu.Unlock()
		if r.config.Prompt != "" {
			if err := r.Send(context.Background(), r.config.Prompt); err != nil {
				r.callbacks.Error(fmt.Errorf("send initial Claude prompt: %w", err))
				return
			}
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
		delete(r.pending, envelope.RequestID)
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
	r.pending[id] = &permissionRequest{input: input}
	r.mu.Unlock()

	r.callbacks.Interaction(Interaction{
		ID: id, ThreadID: threadID, Kind: "permission", Title: displayName, Prompt: title,
		Choices: []Choice{{ID: "allow", Label: "Allow"}, {ID: "deny", Label: "Deny"}},
		Respond: func(ctx context.Context, response Response) error {
			return r.respondPermission(ctx, id, response)
		},
	})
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

// Send delivers one user message over Claude's stream-json input.
func (r *Runtime) Send(ctx context.Context, text string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	r.mu.Lock()
	if !r.ready {
		r.mu.Unlock()
		return errors.New("claude stream-json is not initialized")
	}
	if r.closing || r.closed {
		r.mu.Unlock()
		return errors.New("claude stream-json input is closed")
	}
	r.active++
	r.settled = false
	r.mu.Unlock()

	err := r.writeJSON(map[string]any{
		"type":               "user",
		"session_id":         "",
		"message":            map[string]any{"role": "user", "content": text},
		"parent_tool_use_id": nil,
	})
	if err != nil {
		r.mu.Lock()
		r.active--
		r.mu.Unlock()
	}
	return err
}

// FinishInput closes Claude stdin after the active turn settles.
func (r *Runtime) FinishInput() error {
	r.mu.Lock()
	r.closing = true
	r.mu.Unlock()
	return r.closeIfIdle()
}

// Stop closes Claude protocol input.
func (r *Runtime) Stop() error {
	r.mu.Lock()
	r.closing = true
	r.active = 0
	r.mu.Unlock()
	return r.closeIfIdle()
}

// Completed reports whether Claude emitted a result for the latest turn.
func (r *Runtime) Completed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.settled
}

func (r *Runtime) closeIfIdle() error {
	r.mu.Lock()
	closeNow := r.ready && r.closing && r.active == 0 && !r.closed
	r.mu.Unlock()
	if !closeNow {
		return nil
	}

	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	r.mu.Lock()
	if r.closed || !r.ready || !r.closing || r.active != 0 {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	r.mu.Unlock()
	return r.stdin.Close()
}

func (r *Runtime) writeJSON(value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	data = append(data, '\n')

	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	r.mu.Lock()
	closed := r.closed
	r.mu.Unlock()
	if closed {
		return io.ErrClosedPipe
	}
	_, err = r.stdin.Write(data)
	return err
}
