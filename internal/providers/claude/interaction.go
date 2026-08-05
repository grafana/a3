package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/grafana/a3/internal/providers"
)

type claudeToolRequest struct {
	Subtype                 string            `json:"subtype"`
	ToolName                string            `json:"tool_name"`
	Title                   string            `json:"title"`
	DisplayName             string            `json:"display_name"`
	Input                   json.RawMessage   `json:"input"`
	Description             string            `json:"description"`
	PermissionSuggestions   []json.RawMessage `json:"permission_suggestions"`
	BlockedPath             *string           `json:"blocked_path"`
	DecisionReason          string            `json:"decision_reason"`
	ToolUseID               string            `json:"tool_use_id"`
	AgentID                 string            `json:"agent_id"`
	RequiresUserInteraction bool              `json:"requires_user_interaction"`
}

func (r *Runtime) handleCanUseTool(id string, raw json.RawMessage) error {
	var native claudeToolRequest
	if json.Unmarshal(raw, &native) != nil ||
		native.Subtype != canUseToolSubtype || native.ToolName == "" || native.ToolUseID == "" ||
		!validJSONObject(native.Input) {
		return r.writeControlError(id, "Invalid tool permission request")
	}
	if native.ToolName == "AskUserQuestion" {
		return r.handleAskUserQuestion(id, native)
	}
	if !r.config.Interactions || r.callbacks.Interaction == nil {
		return r.writeControlSuccess(id, map[string]any{
			"behavior": "deny",
			"message":  "Denied because interactive approval is unavailable",
		})
	}

	suggestions, err := parseClaudePermissionSuggestions(native.PermissionSuggestions)
	if err != nil {
		return r.writeControlError(id, "Invalid permission suggestions")
	}
	decisions := []providers.InteractionDecision{{
		Label: "Allow once", Effect: providers.InteractionDecisionAllow, Scope: providers.InteractionScopeOnce,
	}}
	for _, suggestion := range suggestions {
		decisions = append(decisions, suggestion.decision)
	}
	decisions = append(decisions, providers.InteractionDecision{
		Label: "Deny", Effect: providers.InteractionDecisionDeny, Scope: providers.InteractionScopeOnce,
	})

	input := append(json.RawMessage(nil), native.Input...)
	request := providers.Interaction{
		Kind:      providers.InteractionKindPermission,
		Title:     safeClaudeDisplay(firstNonEmpty(native.DisplayName, native.ToolName)),
		Message:   safeClaudeDisplay(firstNonEmpty(native.Title, native.Description, native.DecisionReason, "Claude requests permission to use a tool")),
		Decisions: decisions,
		Context:   claudePermissionContext(native),
		Respond: func(ctx context.Context, response providers.InteractionResponse) error {
			payload, err := claudePermissionResponse(input, suggestions, response)
			if err != nil {
				return err
			}
			return r.writeControlSuccessContext(ctx, id, payload)
		},
	}
	return r.relayControlRequest(id, request)
}

type claudePermissionSuggestion struct {
	raw      json.RawMessage
	decision providers.InteractionDecision
}

func parseClaudePermissionSuggestions(raw []json.RawMessage) ([]claudePermissionSuggestion, error) {
	result := make([]claudePermissionSuggestion, 0, len(raw))
	for _, encoded := range raw {
		var value struct {
			Type  string `json:"type"`
			Rules []struct {
				ToolName    string  `json:"toolName"`
				RuleContent *string `json:"ruleContent"`
			} `json:"rules"`
			Behavior    string   `json:"behavior"`
			Mode        string   `json:"mode"`
			Directories []string `json:"directories"`
			Destination string   `json:"destination"`
		}
		if decodeClaudeStrict(encoded, &value) != nil || value.Type == "" {
			return nil, errors.New("invalid Claude permission suggestion")
		}
		label := ""
		effectDescription := ""
		switch value.Type {
		case "addRules", "replaceRules", "removeRules":
			if len(value.Rules) == 0 || !validClaudePermissionBehavior(value.Behavior) || value.Mode != "" || len(value.Directories) != 0 {
				return nil, errors.New("invalid Claude rule permission suggestion")
			}
			for _, rule := range value.Rules {
				if rule.ToolName == "" {
					return nil, errors.New("invalid Claude permission rule")
				}
			}
			action := map[string]string{
				"addRules": "add", "replaceRules": "replace", "removeRules": "remove",
			}[value.Type]
			label = fmt.Sprintf("Allow once and %s %s rules", action, value.Behavior)
			effectDescription = fmt.Sprintf("%s %d %s permission rule(s)", titleCaseAction(action), len(value.Rules), value.Behavior)
		case "setMode":
			if !validClaudePermissionMode(value.Mode) || len(value.Rules) != 0 || value.Behavior != "" || len(value.Directories) != 0 {
				return nil, errors.New("invalid Claude permission mode suggestion")
			}
			label = "Allow and set mode to " + value.Mode
			effectDescription = "Set Claude permission mode to " + value.Mode
		case "addDirectories", "removeDirectories":
			if len(value.Directories) == 0 || len(value.Rules) != 0 || value.Behavior != "" || value.Mode != "" {
				return nil, errors.New("invalid Claude directory permission suggestion")
			}
			for _, directory := range value.Directories {
				if directory == "" {
					return nil, errors.New("invalid Claude permission directory")
				}
			}
			action := "add"
			if value.Type == "removeDirectories" {
				action = "remove"
			}
			label = "Allow once and " + action + " directory access"
			effectDescription = fmt.Sprintf("%s %d allowed director%s", titleCaseAction(action), len(value.Directories), pluralSuffix(len(value.Directories)))
		default:
			return nil, errors.New("unsupported Claude permission suggestion")
		}
		scope := providers.InteractionScopePersistent
		destination := ""
		switch value.Destination {
		case "session":
			scope = providers.InteractionScopeConversation
			destination = "the current conversation"
		case "userSettings":
			destination = "user settings"
		case "projectSettings":
			destination = "project settings"
		case "localSettings":
			destination = "local project settings"
		default:
			return nil, errors.New("invalid Claude permission destination")
		}
		result = append(result, claudePermissionSuggestion{
			raw: append(json.RawMessage(nil), encoded...),
			decision: providers.InteractionDecision{
				Label: safeClaudeDisplay(label), Description: safeClaudeDisplay(effectDescription + " in " + destination + "."),
				Effect: providers.InteractionDecisionAllow, Scope: scope,
			},
		})
	}
	return result, nil
}

func pluralSuffix(count int) string {
	if count == 1 {
		return "y"
	}
	return "ies"
}

func titleCaseAction(action string) string {
	switch action {
	case "add":
		return "Add"
	case "replace":
		return "Replace"
	case "remove":
		return "Remove"
	default:
		return action
	}
}

func validClaudePermissionBehavior(value string) bool {
	return value == "allow" || value == "deny" || value == "ask"
}

func validClaudePermissionMode(value string) bool {
	switch value {
	case "default", "acceptEdits", "plan", "bypassPermissions", "dontAsk", "auto":
		return true
	default:
		return false
	}
}

func claudePermissionResponse(input json.RawMessage, suggestions []claudePermissionSuggestion, response providers.InteractionResponse) (map[string]any, error) {
	if response.Cancel {
		return map[string]any{"behavior": "deny", "message": "Canceled by user", "interrupt": true}, nil
	}
	if response.Decision == 0 {
		return map[string]any{"behavior": "allow", "updatedInput": input}, nil
	}
	suggestionIndex := response.Decision - 1
	if suggestionIndex >= 0 && suggestionIndex < len(suggestions) {
		suggestion := suggestions[suggestionIndex]
		payload := map[string]any{
			"behavior":           "allow",
			"updatedInput":       input,
			"updatedPermissions": []json.RawMessage{suggestion.raw},
		}
		return payload, nil
	}
	if response.Decision == len(suggestions)+1 {
		return map[string]any{"behavior": "deny", "message": "Denied by user"}, nil
	}
	return nil, errors.New("invalid normalized Claude permission response")
}

func claudePermissionContext(request claudeToolRequest) providers.InteractionContext {
	var input map[string]any
	if err := json.Unmarshal(request.Input, &input); err != nil {
		return providers.InteractionContext{Tool: safeClaudeDisplay(request.ToolName)}
	}
	command := firstString(input, "command")
	workdir := firstString(input, "cwd", "workdir")
	path := firstString(input, "file_path", "path")
	detail := ""
	if request.BlockedPath != nil {
		detail = *request.BlockedPath
	} else if command == "" && path != "" {
		detail = path
	}
	return providers.InteractionContext{
		Tool: safeClaudeDisplay(request.ToolName), Command: safeClaudeDisplay(command),
		Workdir: safeClaudeDisplay(workdir), Reason: safeClaudeDisplay(request.DecisionReason),
		Detail: safeClaudeDisplay(detail),
	}
}

type claudeAskInput struct {
	Questions []claudeAskQuestion `json:"questions"`
}

type claudeAskQuestion struct {
	Question    string            `json:"question"`
	Header      string            `json:"header"`
	Options     []claudeAskOption `json:"options"`
	MultiSelect *bool             `json:"multiSelect"`
}

type claudeAskOption struct {
	Label       string `json:"label"`
	Description string `json:"description"`
}

func (r *Runtime) handleAskUserQuestion(id string, native claudeToolRequest) error {
	var input claudeAskInput
	if decodeClaudeStrict(native.Input, &input) != nil || !native.RequiresUserInteraction || len(input.Questions) < 1 || len(input.Questions) > 4 {
		return r.denyInvalidToolRequest(id)
	}
	questions := make([]providers.InteractionQuestion, 0, len(input.Questions))
	seenQuestions := make(map[string]struct{}, len(input.Questions))
	seenPrompts := make(map[string]struct{}, len(input.Questions))
	for _, question := range input.Questions {
		prompt := safeClaudeDisplay(question.Question)
		header := safeClaudeDisplay(question.Header)
		if prompt == "" || header == "" || utf8.RuneCountInString(header) > 12 || question.MultiSelect == nil || len(question.Options) < 2 || len(question.Options) > 4 {
			return r.denyInvalidToolRequest(id)
		}
		if _, duplicate := seenQuestions[question.Question]; duplicate {
			return r.denyInvalidToolRequest(id)
		}
		if _, collision := seenPrompts[prompt]; collision {
			return r.denyInvalidToolRequest(id)
		}
		seenQuestions[question.Question] = struct{}{}
		seenPrompts[prompt] = struct{}{}
		kind := providers.InteractionQuestionSelect
		if *question.MultiSelect {
			kind = providers.InteractionQuestionMultiSelect
		}
		normalized := providers.InteractionQuestion{
			Prompt: prompt, Kind: kind, Required: true,
		}
		seenOptions := make(map[string]struct{}, len(question.Options))
		for _, option := range question.Options {
			label := safeClaudeDisplay(option.Label)
			description := safeClaudeDisplay(option.Description)
			if label == "" || description == "" {
				return r.denyInvalidToolRequest(id)
			}
			if _, collision := seenOptions[label]; collision {
				return r.denyInvalidToolRequest(id)
			}
			seenOptions[label] = struct{}{}
			normalized.Options = append(normalized.Options, providers.InteractionOption{
				Label: label, Description: description,
			})
		}
		questions = append(questions, normalized)
	}
	if !r.config.Interactions || r.callbacks.Interaction == nil {
		return r.writeControlSuccess(id, map[string]any{
			"behavior": "deny", "message": "Denied because interactive input is unavailable",
		})
	}

	originalQuestions := append(json.RawMessage(nil), questionArrayRaw(native.Input)...)
	request := providers.Interaction{
		Kind:      providers.InteractionKindQuestion,
		Title:     safeClaudeDisplay(input.Questions[0].Header),
		Message:   "Claude needs input to continue",
		Questions: questions,
		Context:   providers.InteractionContext{Tool: "AskUserQuestion"},
		Respond: func(ctx context.Context, response providers.InteractionResponse) error {
			if response.Cancel {
				return r.writeControlSuccessContext(ctx, id, map[string]any{
					"behavior": "deny", "message": "Canceled by user", "interrupt": true,
				})
			}
			answers, err := claudeQuestionAnswers(input.Questions, response.Answers)
			if err != nil {
				return err
			}
			return r.writeControlSuccessContext(ctx, id, map[string]any{
				"behavior": "allow",
				"updatedInput": map[string]any{
					"questions": originalQuestions,
					"answers":   answers,
				},
			})
		},
	}
	return r.relayControlRequest(id, request)
}

func questionArrayRaw(input json.RawMessage) json.RawMessage {
	var object map[string]json.RawMessage
	if json.Unmarshal(input, &object) != nil {
		return nil
	}
	return object["questions"]
}

func claudeQuestionAnswers(questions []claudeAskQuestion, normalized []providers.InteractionAnswer) (map[string]string, error) {
	answers, err := normalizedClaudeAnswers(len(questions), normalized)
	if err != nil {
		return nil, err
	}
	result := make(map[string]string, len(questions))
	for index, question := range questions {
		answer, ok := answers[index]
		if !ok || len(answer.Options) == 0 || (!*question.MultiSelect && len(answer.Options) != 1) {
			return nil, errors.New("invalid normalized Claude question answer")
		}
		labels := make([]string, 0, len(answer.Options))
		seen := make(map[int]struct{}, len(answer.Options))
		for _, option := range answer.Options {
			if option < 0 || option >= len(question.Options) {
				return nil, errors.New("invalid normalized Claude question option")
			}
			if _, duplicate := seen[option]; duplicate {
				return nil, errors.New("duplicate normalized Claude question option")
			}
			seen[option] = struct{}{}
			labels = append(labels, question.Options[option].Label)
		}
		result[question.Question] = strings.Join(labels, ", ")
	}
	return result, nil
}

func (r *Runtime) denyInvalidToolRequest(id string) error {
	return r.writeControlSuccess(id, map[string]any{
		"behavior": "deny", "message": "Unsupported interactive tool request",
	})
}

type claudeElicitationRequest struct {
	Subtype         string          `json:"subtype"`
	ServerName      string          `json:"mcp_server_name"`
	Message         string          `json:"message"`
	Mode            string          `json:"mode"`
	RequestedSchema json.RawMessage `json:"requested_schema"`
}

func (r *Runtime) handleElicitation(id string, raw json.RawMessage) error {
	var native claudeElicitationRequest
	if json.Unmarshal(raw, &native) != nil || native.Subtype != elicitationSubtype || native.ServerName == "" || native.Message == "" {
		return r.writeControlError(id, "Invalid elicitation request")
	}
	if native.Mode != "form" {
		return r.writeControlSuccess(id, map[string]any{"action": "decline"})
	}
	fields, questions, err := parseClaudeForm(native.RequestedSchema)
	if err != nil {
		return r.writeControlSuccess(id, map[string]any{"action": "decline"})
	}
	if !r.config.Interactions || r.callbacks.Interaction == nil {
		return r.writeControlSuccess(id, map[string]any{"action": "decline"})
	}
	request := providers.Interaction{
		Kind: providers.InteractionKindForm, Title: safeClaudeDisplay(native.ServerName),
		Message: safeClaudeDisplay(native.Message), Questions: questions,
		Context: providers.InteractionContext{Tool: "mcp-elicitation"},
		Validate: func(response providers.InteractionResponse) error {
			if response.Cancel {
				return nil
			}
			_, err := claudeFormContent(fields, response.Answers)
			return err
		},
		Respond: func(ctx context.Context, response providers.InteractionResponse) error {
			if response.Cancel {
				return r.writeControlSuccessContext(ctx, id, map[string]any{"action": "cancel"})
			}
			content, err := claudeFormContent(fields, response.Answers)
			if err != nil {
				return err
			}
			return r.writeControlSuccessContext(ctx, id, map[string]any{"action": "accept", "content": content})
		},
	}
	return r.relayControlRequest(id, request)
}

func (r *Runtime) relayControlRequest(id string, interaction providers.Interaction) error {
	request := newClaudeControlRequest()
	nativeRespond := interaction.Respond
	interaction.Respond = func(ctx context.Context, response providers.InteractionResponse) error {
		if !request.claimResponse() {
			return providers.ErrInteractionClosed
		}
		err := nativeRespond(ctx, response)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				if !request.cancelResponse() {
					return providers.ErrInteractionClosed
				}
				r.forgetControlRequest(id, request)
				return err
			}
			if !request.failResponse(err) {
				return providers.ErrInteractionClosed
			}
			r.fail(fmt.Errorf("write Claude interaction response: %w", err))
			return err
		}
		if !request.finishResponse() {
			return providers.ErrInteractionClosed
		}
		r.forgetControlRequest(id, request)
		return nil
	}

	r.mu.Lock()
	if r.closed || r.failed {
		r.mu.Unlock()
		request.cancel()
		return errors.New("Claude runtime is closed")
	}
	if r.requests[id] != nil {
		r.mu.Unlock()
		request.cancel()
		return errors.New("duplicate Claude control request ID")
	}
	r.requests[id] = request
	r.mu.Unlock()
	handle := r.callbacks.Interaction(interaction)
	request.setHandle(handle)
	return nil
}

func (r *Runtime) forgetControlRequest(id string, request *claudeControlRequest) {
	r.mu.Lock()
	if r.requests[id] == request {
		delete(r.requests, id)
	}
	r.mu.Unlock()
}

type claudeControlRequestState uint8

const (
	claudeRequestPending claudeControlRequestState = iota
	claudeRequestResponding
	claudeRequestResponded
	claudeRequestCanceled
	claudeRequestFailed
)

type claudeControlRequest struct {
	mu     sync.Mutex
	state  claudeControlRequestState
	handle providers.InteractionHandle
	err    error
}

func newClaudeControlRequest() *claudeControlRequest {
	return &claudeControlRequest{state: claudeRequestPending}
}

func (r *claudeControlRequest) setHandle(handle providers.InteractionHandle) {
	if handle == nil {
		handle = discardClaudeInteractionHandle{}
	}
	r.mu.Lock()
	r.handle = handle
	state, err := r.state, r.err
	r.mu.Unlock()
	switch state {
	case claudeRequestCanceled:
		handle.Cancel()
	case claudeRequestFailed:
		handle.Fail(err)
	}
}

func (r *claudeControlRequest) claimResponse() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.state != claudeRequestPending {
		return false
	}
	r.state = claudeRequestResponding
	return true
}

func (r *claudeControlRequest) finishResponse() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.state == claudeRequestResponding {
		r.state = claudeRequestResponded
		return true
	}
	return false
}

func (r *claudeControlRequest) failResponse(err error) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.state == claudeRequestResponding {
		r.state = claudeRequestFailed
		r.err = err
		return true
	}
	return false
}

func (r *claudeControlRequest) cancelResponse() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.state != claudeRequestResponding {
		return false
	}
	r.state = claudeRequestCanceled
	return true
}

func (r *claudeControlRequest) cancel() {
	r.settle(claudeRequestCanceled, nil)
}

func (r *claudeControlRequest) fail(err error) {
	r.settle(claudeRequestFailed, err)
}

func (r *claudeControlRequest) settle(state claudeControlRequestState, err error) {
	r.mu.Lock()
	if r.state != claudeRequestPending && r.state != claudeRequestResponding {
		r.mu.Unlock()
		return
	}
	r.state = state
	r.err = err
	handle := r.handle
	r.mu.Unlock()
	if handle == nil {
		return
	}
	if state == claudeRequestFailed {
		handle.Fail(err)
	} else {
		handle.Cancel()
	}
}

type discardClaudeInteractionHandle struct{}

func (discardClaudeInteractionHandle) Resolve()   {}
func (discardClaudeInteractionHandle) Cancel()    {}
func (discardClaudeInteractionHandle) Fail(error) {}
