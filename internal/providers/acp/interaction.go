package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	acpsdk "github.com/coder/acp-go-sdk"
)

var (
	// ErrInteractionResponded reports a reply to an already settled prompt.
	ErrInteractionResponded = errors.New("interaction already responded")
	// ErrInvalidInteractionResponse reports a reply the prompt cannot accept.
	ErrInvalidInteractionResponse = errors.New("invalid interaction response")
)

// Choice is one selectable answer offered by an agent prompt.
type Choice struct {
	ID               string
	Label            string
	Description      string
	PermissionEffect string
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

// permissionRequest bridges a3's asynchronous interaction reply onto the
// SDK's blocking RequestPermission callback. The SDK dispatches requests on a
// separate goroutine, so its connection reader continues processing messages.
type permissionRequest struct {
	runtime  *Runtime
	key      string
	options  map[string]struct{}
	canceled chan struct{}
	result   chan acpsdk.RequestPermissionOutcome

	mu   sync.Mutex
	done bool
}

// RequestPermission implements acpsdk.Client and waits until the a3 caller
// answers, cancels, or the provider request is withdrawn.
func (r *Runtime) RequestPermission(ctx context.Context, request acpsdk.RequestPermissionRequest) (acpsdk.RequestPermissionResponse, error) {
	if len(request.Options) == 0 {
		err := fmt.Errorf("%s ACP permission request offered no options", r.config.Agent)
		r.fail(err)
		return acpsdk.RequestPermissionResponse{}, err
	}

	choices := make([]Choice, 0, len(request.Options))
	options := make(map[string]struct{}, len(request.Options))
	for _, option := range request.Options {
		optionID := string(option.OptionId)
		if optionID == "" {
			continue
		}
		label := option.Name
		if label == "" {
			label = optionLabel(string(option.Kind))
		}
		choices = append(choices, Choice{ID: optionID, Label: label, PermissionEffect: permissionEffect(string(option.Kind))})
		options[optionID] = struct{}{}
	}
	if len(choices) == 0 {
		err := fmt.Errorf("%s ACP permission request offered no identified options", r.config.Agent)
		r.fail(err)
		return acpsdk.RequestPermissionResponse{}, err
	}

	interactionID := string(request.ToolCall.ToolCallId)
	if interactionID == "" {
		interactionID = r.nextPermissionKey()
	}
	permission := r.newPermissionRequest(interactionID, options)
	kind := ""
	if request.ToolCall.Kind != nil {
		kind = string(*request.ToolCall.Kind)
	}
	title := ""
	if request.ToolCall.Title != nil {
		title = *request.ToolCall.Title
	}
	r.publishInteraction(Interaction{
		ID:      interactionID,
		Kind:    "permission",
		Title:   approvalTitle(kind),
		Prompt:  firstText(title, rawInputLabel(request.ToolCall.RawInput)),
		Choices: choices,
		// ACP permission prompts accept exactly one offered option, never text.
		Canceled: permission.canceled,
		Respond:  permission.send,
	})

	select {
	case outcome := <-permission.result:
		return acpsdk.RequestPermissionResponse{Outcome: outcome}, nil
	case <-permission.canceled:
		return acpsdk.RequestPermissionResponse{}, context.Canceled
	case <-ctx.Done():
		select {
		case outcome := <-permission.result:
			return acpsdk.RequestPermissionResponse{Outcome: outcome}, nil
		default:
		}
		permission.resolveExternally()
		r.forgetPermission(permission)
		return acpsdk.RequestPermissionResponse{}, ctx.Err()
	}
}

func permissionEffect(kind string) string {
	switch kind {
	case "allow_once", "allow_always":
		return kind
	case "reject_once":
		return "deny_once"
	case "reject_always":
		return "deny_always"
	default:
		return ""
	}
}

func (r *Runtime) nextPermissionKey() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nextPermissionID++
	return fmt.Sprintf("acp-permission-%d", r.nextPermissionID)
}

func (r *Runtime) newPermissionRequest(key string, options map[string]struct{}) *permissionRequest {
	permission := &permissionRequest{
		runtime:  r,
		key:      key,
		options:  options,
		canceled: make(chan struct{}),
		result:   make(chan acpsdk.RequestPermissionOutcome, 1),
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
	if p.runtime.stdin.closed() {
		return fmt.Errorf("write %s ACP permission response: %w", p.runtime.config.Agent, io.ErrClosedPipe)
	}
	p.done = true
	p.result <- outcome
	p.runtime.forgetPermission(p)
	return nil
}

// resolveExternally settles the prompt without a reply because the run ended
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

func permissionOutcome(response Response, options map[string]struct{}) (acpsdk.RequestPermissionOutcome, error) {
	if response.Cancel {
		if len(response.ChoiceIDs) > 0 || response.Text != "" {
			return acpsdk.RequestPermissionOutcome{}, fmt.Errorf("%w: cancellation must not include an answer", ErrInvalidInteractionResponse)
		}
		return acpsdk.NewRequestPermissionOutcomeCancelled(), nil
	}
	if response.Text != "" {
		return acpsdk.RequestPermissionOutcome{}, fmt.Errorf("%w: text is not accepted", ErrInvalidInteractionResponse)
	}
	if len(response.ChoiceIDs) != 1 {
		return acpsdk.RequestPermissionOutcome{}, fmt.Errorf("%w: select exactly one choice", ErrInvalidInteractionResponse)
	}
	if _, ok := options[response.ChoiceIDs[0]]; !ok {
		return acpsdk.RequestPermissionOutcome{}, fmt.Errorf("%w: unknown choice %q", ErrInvalidInteractionResponse, response.ChoiceIDs[0])
	}
	return acpsdk.NewRequestPermissionOutcomeSelected(acpsdk.PermissionOptionId(response.ChoiceIDs[0])), nil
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
func rawInputLabel(raw any) string {
	if raw == nil {
		return ""
	}
	var input map[string]any
	switch value := raw.(type) {
	case map[string]any:
		input = value
	default:
		encoded, err := json.Marshal(raw)
		if err != nil || json.Unmarshal(encoded, &input) != nil {
			return ""
		}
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
