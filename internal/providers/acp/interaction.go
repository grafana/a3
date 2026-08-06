package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
)

var (
	// ErrInteractionResponded reports a reply to an already settled prompt.
	ErrInteractionResponded = errors.New("interaction already responded")
	// ErrInvalidInteractionResponse reports a reply the prompt cannot accept.
	ErrInvalidInteractionResponse = errors.New("invalid interaction response")
)

// Choice is one selectable answer offered by an agent prompt.
type Choice struct {
	ID          string
	Label       string
	Description string
}

// Response is the caller's answer to one running interaction.
type Response struct {
	ChoiceIDs []string
	Text      string
	Cancel    bool
}

// Interaction is one agent-initiated prompt awaiting a decision.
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
	Canceled  <-chan struct{}
	Respond   func(context.Context, Response) error
}

// permissionRequest serializes one outstanding session/request_permission reply.
type permissionRequest struct {
	runtime   *Runtime
	key       string
	requestID json.RawMessage
	options   map[string]struct{}
	canceled  chan struct{}

	mu   sync.Mutex
	done bool
}

func (r *Runtime) handleAgentRequest(id json.RawMessage, method string, params json.RawMessage) {
	if method == "session/request_permission" {
		r.handlePermissionRequest(id, params)
		return
	}
	// a3 advertises no filesystem or terminal client capabilities, so anything
	// else is optional and is declined without ending the run.
	if err := r.respondError(id, -32601, "method not supported"); err != nil {
		r.fail(fmt.Errorf("decline %s ACP request %q: %w", r.config.Agent, method, err))
	}
}

func (r *Runtime) handlePermissionRequest(id, raw json.RawMessage) {
	var request struct {
		SessionID string `json:"sessionId"`
		ToolCall  struct {
			ToolCallID string          `json:"toolCallId"`
			Title      string          `json:"title"`
			Kind       string          `json:"kind"`
			RawInput   json.RawMessage `json:"rawInput"`
		} `json:"toolCall"`
		Options []struct {
			OptionID string `json:"optionId"`
			Name     string `json:"name"`
			Kind     string `json:"kind"`
		} `json:"options"`
	}
	if err := json.Unmarshal(raw, &request); err != nil {
		r.fail(fmt.Errorf("decode %s ACP permission request: %w", r.config.Agent, err))
		return
	}
	if len(request.Options) == 0 {
		r.fail(fmt.Errorf("%s ACP permission request offered no options", r.config.Agent))
		return
	}

	choices := make([]Choice, 0, len(request.Options))
	options := make(map[string]struct{}, len(request.Options))
	for _, option := range request.Options {
		if option.OptionID == "" {
			continue
		}
		label := option.Name
		if label == "" {
			label = optionLabel(option.Kind)
		}
		choices = append(choices, Choice{ID: option.OptionID, Label: label})
		options[option.OptionID] = struct{}{}
	}
	if len(choices) == 0 {
		r.fail(fmt.Errorf("%s ACP permission request offered no identified options", r.config.Agent))
		return
	}

	interactionID := request.ToolCall.ToolCallID
	if interactionID == "" {
		interactionID = strings.TrimSpace(string(id))
	}
	permission := r.newPermissionRequest(id, options)
	interaction := Interaction{
		ID:      interactionID,
		Kind:    "permission",
		Title:   approvalTitle(request.ToolCall.Kind),
		Prompt:  firstText(request.ToolCall.Title, rawInputLabel(request.ToolCall.RawInput)),
		Choices: choices,
		// ACP permission prompts accept exactly one offered option, never text.
		Canceled: permission.canceled,
		Respond:  permission.send,
	}
	r.publishInteraction(interaction)
}

func (r *Runtime) newPermissionRequest(id json.RawMessage, options map[string]struct{}) *permissionRequest {
	permission := &permissionRequest{
		runtime:   r,
		key:       strings.TrimSpace(string(id)),
		requestID: rawID(id),
		options:   options,
		canceled:  make(chan struct{}),
	}
	r.mu.Lock()
	if r.settled {
		r.mu.Unlock()
		permission.resolveExternally()
		return permission
	}
	r.permissions[permission.key] = permission
	r.mu.Unlock()
	return permission
}

func (r *Runtime) publishInteraction(interaction Interaction) {
	if r.callbacks.Interaction != nil {
		r.callbacks.Interaction(interaction)
		return
	}
	if err := interaction.Respond(context.Background(), Response{Cancel: true}); err != nil {
		r.fail(fmt.Errorf("cancel unhandled %s interaction: %w", r.config.Agent, err))
	}
}

func (p *permissionRequest) send(ctx context.Context, response Response) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	outcome, err := permissionOutcome(response, p.options)
	if err != nil {
		return err
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.done {
		return ErrInteractionResponded
	}
	if err := p.runtime.respond(p.requestID, map[string]any{"outcome": outcome}); err != nil {
		return err
	}
	p.done = true
	p.runtime.forgetPermission(p)
	return nil
}

// resolveExternally settles the prompt without a reply, because the run ended
// or the agent stopped waiting for one.
func (p *permissionRequest) resolveExternally() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.done {
		return
	}
	p.done = true
	close(p.canceled)
}

func (r *Runtime) forgetPermission(permission *permissionRequest) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.permissions[permission.key] == permission {
		delete(r.permissions, permission.key)
	}
}

func permissionOutcome(response Response, options map[string]struct{}) (map[string]any, error) {
	if response.Cancel {
		if len(response.ChoiceIDs) > 0 || response.Text != "" {
			return nil, fmt.Errorf("%w: cancellation must not include an answer", ErrInvalidInteractionResponse)
		}
		return map[string]any{"outcome": "cancelled"}, nil
	}
	if response.Text != "" {
		return nil, fmt.Errorf("%w: text is not accepted", ErrInvalidInteractionResponse)
	}
	if len(response.ChoiceIDs) != 1 {
		return nil, fmt.Errorf("%w: select exactly one choice", ErrInvalidInteractionResponse)
	}
	if _, ok := options[response.ChoiceIDs[0]]; !ok {
		return nil, fmt.Errorf("%w: unknown choice %q", ErrInvalidInteractionResponse, response.ChoiceIDs[0])
	}
	return map[string]any{"outcome": "selected", "optionId": response.ChoiceIDs[0]}, nil
}

// approvalTitle names the decision being requested from the tool-call kind.
func approvalTitle(kind string) string {
	switch kind {
	case "execute":
		return "Approve command"
	case "edit", "delete", "move":
		return "Approve file change"
	case "fetch":
		return "Approve web request"
	default:
		return "Approve tool call"
	}
}

func optionLabel(kind string) string {
	switch kind {
	case "allow_once":
		return "Allow once"
	case "allow_always":
		return "Always allow"
	case "reject_once":
		return "Reject"
	case "reject_always":
		return "Always reject"
	default:
		return kind
	}
}

// rawInputLabel picks the most descriptive scalar from a tool call's raw input.
func rawInputLabel(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var input map[string]any
	if json.Unmarshal(raw, &input) != nil {
		return ""
	}
	for _, key := range []string{"command", "file_path", "filePath", "path", "abs_path", "url", "query", "pattern", "prompt"} {
		if value, ok := input[key].(string); ok && value != "" {
			return value
		}
	}
	return ""
}

func firstText(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
