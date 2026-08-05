package codexapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	ErrInteractionResponded       = errors.New("interaction already responded")
	ErrInvalidInteractionResponse = errors.New("invalid interaction response")
)

type Choice struct {
	ID          string
	Label       string
	Description string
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
	Canceled  <-chan struct{}
	Respond   func(context.Context, Response) error
}

func (r *Runtime) handleInteractionRequest(id json.RawMessage, method string, params json.RawMessage) bool {
	switch method {
	case "item/commandExecution/requestApproval":
		r.handleCommandApproval(id, params)
	case "item/fileChange/requestApproval":
		r.handleFileChangeApproval(id, params)
	case "item/permissions/requestApproval":
		r.handlePermissionsApproval(id, params)
	case "item/tool/requestUserInput":
		r.handleUserInput(id, params)
	default:
		return false
	}
	return true
}

type approvalRequest struct {
	ThreadID           string            `json:"threadId"`
	ItemID             string            `json:"itemId"`
	ApprovalID         string            `json:"approvalId"`
	Command            string            `json:"command"`
	Cwd                string            `json:"cwd"`
	Reason             string            `json:"reason"`
	GrantRoot          string            `json:"grantRoot"`
	AvailableDecisions []json.RawMessage `json:"availableDecisions"`
	Permissions        json.RawMessage   `json:"permissions"`
}

func (r *Runtime) handleCommandApproval(id, raw json.RawMessage) {
	var request approvalRequest
	if err := json.Unmarshal(raw, &request); err != nil || request.ItemID == "" {
		r.fail(errors.New("decode codex command approval request"))
		return
	}
	interactionID := request.ApprovalID
	if interactionID == "" {
		interactionID = request.ItemID
	}
	choices, decisions := approvalDecisions(request.AvailableDecisions)
	interaction := Interaction{
		ID:       interactionID,
		ThreadID: r.publicThreadID(request.ThreadID),
		Kind:     "permission",
		Title:    "Approve command",
		Prompt:   firstInteractionText(request.Reason, request.Command),
		Choices:  choices,
		Canceled: make(chan struct{}),
	}
	interaction.Respond = guardedResponse(func(response Response) error {
		decision, err := approvalDecision(response, decisions)
		if err != nil {
			return err
		}
		return r.writeResponse(id, map[string]any{"decision": decision})
	})
	r.publishInteraction(interaction)
}

func (r *Runtime) handleFileChangeApproval(id, raw json.RawMessage) {
	var request approvalRequest
	if err := json.Unmarshal(raw, &request); err != nil || request.ItemID == "" {
		r.fail(errors.New("decode codex file change approval request"))
		return
	}
	choices, decisions := approvalDecisions(nil)
	interaction := Interaction{
		ID:       request.ItemID,
		ThreadID: r.publicThreadID(request.ThreadID),
		Kind:     "permission",
		Title:    "Approve file changes",
		Prompt:   firstInteractionText(request.Reason, request.GrantRoot),
		Choices:  choices,
		Canceled: make(chan struct{}),
	}
	interaction.Respond = guardedResponse(func(response Response) error {
		decision, err := approvalDecision(response, decisions)
		if err != nil {
			return err
		}
		return r.writeResponse(id, map[string]any{"decision": decision})
	})
	r.publishInteraction(interaction)
}

func (r *Runtime) handlePermissionsApproval(id, raw json.RawMessage) {
	var request approvalRequest
	if err := json.Unmarshal(raw, &request); err != nil || request.ItemID == "" || len(request.Permissions) == 0 {
		r.fail(errors.New("decode codex permissions approval request"))
		return
	}
	var requestedPermissions any
	if err := json.Unmarshal(request.Permissions, &requestedPermissions); err != nil {
		r.fail(errors.New("decode codex requested permissions"))
		return
	}
	interaction := Interaction{
		ID:       request.ItemID,
		ThreadID: r.publicThreadID(request.ThreadID),
		Kind:     "permission",
		Title:    "Grant permissions",
		Prompt:   firstInteractionText(request.Reason, request.Cwd),
		Choices:  defaultApprovalChoices(),
		Canceled: make(chan struct{}),
	}
	interaction.Respond = guardedResponse(func(response Response) error {
		decision, err := simpleApprovalDecision(response)
		if err != nil {
			return err
		}
		if decision == "cancel" {
			return r.writeRPCError(id, "interaction cancelled")
		}
		permissions := requestedPermissions
		scope := "turn"
		switch decision {
		case "accept":
		case "acceptForSession":
			scope = "session"
		case "decline":
			permissions = map[string]any{}
		default:
			return fmt.Errorf("%w: unsupported choice %q", ErrInvalidInteractionResponse, decision)
		}
		return r.writeResponse(id, map[string]any{"permissions": permissions, "scope": scope})
	})
	r.publishInteraction(interaction)
}

type userInputRequest struct {
	ThreadID         string                     `json:"threadId"`
	ItemID           string                     `json:"itemId"`
	AutoResolutionMS *uint64                    `json:"autoResolutionMs"`
	Questions        []userInputQuestionRequest `json:"questions"`
}

type userInputQuestionRequest struct {
	ID       string                   `json:"id"`
	Header   string                   `json:"header"`
	Question string                   `json:"question"`
	IsOther  bool                     `json:"isOther"`
	IsSecret bool                     `json:"isSecret"`
	Options  []userInputOptionRequest `json:"options"`
}

type userInputOptionRequest struct {
	Label       string `json:"label"`
	Description string `json:"description"`
}

// userInputGroup serializes grouped answers, cancellation, and auto-resolution
// around one native JSON-RPC result.
type userInputGroup struct {
	runtime   *Runtime
	requestID json.RawMessage

	mu        sync.Mutex
	questions map[string]userInputQuestion
	answers   map[string][]string
	answered  map[string]bool
	done      bool
	timer     *time.Timer
}

type userInputQuestion struct {
	choices   map[string]struct{}
	allowText bool
	canceled  chan struct{}
}

func (r *Runtime) handleUserInput(id, raw json.RawMessage) {
	var request userInputRequest
	if err := json.Unmarshal(raw, &request); err != nil || request.ItemID == "" || len(request.Questions) == 0 {
		r.fail(errors.New("decode codex user input request"))
		return
	}
	group := &userInputGroup{
		runtime:   r,
		requestID: append(json.RawMessage(nil), id...),
		questions: make(map[string]userInputQuestion, len(request.Questions)),
		answers:   make(map[string][]string, len(request.Questions)),
		answered:  make(map[string]bool, len(request.Questions)),
	}
	interactions := make([]Interaction, 0, len(request.Questions))
	for _, question := range request.Questions {
		if question.ID == "" {
			r.fail(errors.New("decode codex user input request: missing question id"))
			return
		}
		choices := make([]Choice, 0, len(question.Options))
		choiceSet := make(map[string]struct{}, len(question.Options))
		for _, option := range question.Options {
			if option.Label == "" {
				continue
			}
			choices = append(choices, Choice{ID: option.Label, Label: option.Label, Description: option.Description})
			choiceSet[option.Label] = struct{}{}
		}
		kind := "text"
		if len(choices) > 0 {
			kind = "selection"
		}
		canceled := make(chan struct{})
		group.questions[question.ID] = userInputQuestion{
			choices: choiceSet, allowText: question.IsOther, canceled: canceled,
		}
		questionID := question.ID
		interactions = append(interactions, Interaction{
			ID:        request.ItemID + ":" + question.ID,
			ThreadID:  r.publicThreadID(request.ThreadID),
			Kind:      kind,
			Title:     question.Header,
			Prompt:    question.Question,
			Choices:   choices,
			AllowText: question.IsOther,
			Secret:    question.IsSecret,
			Canceled:  canceled,
			Respond: func(ctx context.Context, response Response) error {
				return group.respond(ctx, questionID, response)
			},
		})
	}
	for _, interaction := range interactions {
		r.publishInteraction(interaction)
	}
	group.startAutoResolution(request.AutoResolutionMS)
}

func (g *userInputGroup) respond(ctx context.Context, questionID string, response Response) error {
	if err := interactionContextError(ctx); err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.done || g.answered[questionID] {
		return ErrInteractionResponded
	}
	if response.Cancel {
		if len(response.ChoiceIDs) > 0 || response.Text != "" {
			return fmt.Errorf("%w: cancellation must not include an answer", ErrInvalidInteractionResponse)
		}
		g.done = true
		g.stopTimerLocked()
		g.cancelUnansweredLocked(questionID)
		return g.runtime.writeRPCError(g.requestID, "interaction cancelled")
	}
	question, ok := g.questions[questionID]
	if !ok {
		return fmt.Errorf("%w: unknown question", ErrInvalidInteractionResponse)
	}
	answer, err := userInputAnswer(question, response)
	if err != nil {
		return err
	}
	g.answers[questionID] = answer
	g.answered[questionID] = true
	if len(g.answered) != len(g.questions) {
		return nil
	}
	g.done = true
	g.stopTimerLocked()
	answers := make(map[string]any, len(g.answers))
	for id, values := range g.answers {
		answers[id] = map[string]any{"answers": values}
	}
	return g.runtime.writeResponse(g.requestID, map[string]any{"answers": answers})
}

func (g *userInputGroup) startAutoResolution(milliseconds *uint64) {
	if milliseconds == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.done {
		return
	}
	g.timer = time.AfterFunc(durationMilliseconds(*milliseconds), g.expire)
}

func (g *userInputGroup) expire() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.done {
		return
	}
	g.done = true
	g.cancelUnansweredLocked("")
}

func (g *userInputGroup) cancelUnansweredLocked(except string) {
	for id, question := range g.questions {
		if id == except || g.answered[id] {
			continue
		}
		close(question.canceled)
	}
}

func (g *userInputGroup) stopTimerLocked() {
	if g.timer != nil {
		g.timer.Stop()
	}
}

func durationMilliseconds(milliseconds uint64) time.Duration {
	const maxMilliseconds = uint64((1<<63 - 1) / int64(time.Millisecond))
	if milliseconds > maxMilliseconds {
		return time.Duration(1<<63 - 1)
	}
	return time.Duration(milliseconds) * time.Millisecond
}

func userInputAnswer(question userInputQuestion, response Response) ([]string, error) {
	if response.Cancel {
		return nil, fmt.Errorf("%w: nested cancellation", ErrInvalidInteractionResponse)
	}
	if response.Text != "" && len(response.ChoiceIDs) > 0 {
		return nil, fmt.Errorf("%w: text and choices are mutually exclusive", ErrInvalidInteractionResponse)
	}
	if response.Text != "" {
		if !question.allowText {
			return nil, fmt.Errorf("%w: text is not accepted", ErrInvalidInteractionResponse)
		}
		return []string{response.Text}, nil
	}
	if len(response.ChoiceIDs) > 1 {
		return nil, fmt.Errorf("%w: multiple choices are not accepted", ErrInvalidInteractionResponse)
	}
	if len(response.ChoiceIDs) == 0 {
		if question.allowText {
			return []string{}, nil
		}
		return nil, fmt.Errorf("%w: an answer is required", ErrInvalidInteractionResponse)
	}
	if _, ok := question.choices[response.ChoiceIDs[0]]; !ok {
		return nil, fmt.Errorf("%w: unknown choice", ErrInvalidInteractionResponse)
	}
	return append([]string(nil), response.ChoiceIDs...), nil
}

// publishInteraction forwards a prompt or cancels it when no root callback is installed.
func (r *Runtime) publishInteraction(interaction Interaction) {
	if r.callbacks.Interaction != nil {
		r.callbacks.Interaction(interaction)
		return
	}
	if err := interaction.Respond(context.Background(), Response{Cancel: true}); err != nil {
		r.fail(fmt.Errorf("cancel unhandled codex interaction: %w", err))
	}
}

// approvalDecisions gives every native decision a stable normalized choice ID.
func approvalDecisions(raw []json.RawMessage) ([]Choice, map[string]any) {
	if len(raw) == 0 {
		choices := defaultApprovalChoices()
		decisions := make(map[string]any, len(choices))
		for _, choice := range choices {
			decisions[choice.ID] = choice.ID
		}
		return choices, decisions
	}
	var choices []Choice
	decisions := make(map[string]any)
	for _, encoded := range raw {
		var value any
		if json.Unmarshal(encoded, &value) != nil {
			continue
		}
		id := ""
		switch value := value.(type) {
		case string:
			id = value
		case map[string]any:
			keys := make([]string, 0, len(value))
			for key := range value {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			if len(keys) > 0 {
				id = keys[0]
			}
		}
		if id == "" {
			continue
		}
		baseID := id
		for suffix := 2; decisions[id] != nil; suffix++ {
			id = fmt.Sprintf("%s-%d", baseID, suffix)
		}
		choices = append(choices, Choice{ID: id, Label: approvalLabel(baseID)})
		decisions[id] = value
	}
	return choices, decisions
}

func approvalDecision(response Response, decisions map[string]any) (any, error) {
	selected, err := selectedApprovalChoice(response)
	if err != nil {
		return nil, err
	}
	if response.Cancel {
		return selected, nil
	}
	decision, ok := decisions[selected]
	if !ok {
		return nil, fmt.Errorf("%w: unsupported choice %q", ErrInvalidInteractionResponse, selected)
	}
	return decision, nil
}

func simpleApprovalDecision(response Response) (string, error) {
	selected, err := selectedApprovalChoice(response)
	if err != nil {
		return "", err
	}
	switch selected {
	case "accept", "acceptForSession", "decline", "cancel":
		return selected, nil
	default:
		return "", fmt.Errorf("%w: unsupported choice %q", ErrInvalidInteractionResponse, selected)
	}
}

func selectedApprovalChoice(response Response) (string, error) {
	if response.Cancel {
		if len(response.ChoiceIDs) > 0 || response.Text != "" {
			return "", fmt.Errorf("%w: cancellation must not include an answer", ErrInvalidInteractionResponse)
		}
		return "cancel", nil
	}
	if response.Text != "" || len(response.ChoiceIDs) != 1 {
		return "", fmt.Errorf("%w: select exactly one choice", ErrInvalidInteractionResponse)
	}
	return response.ChoiceIDs[0], nil
}

func defaultApprovalChoices() []Choice {
	return []Choice{
		{ID: "accept", Label: "Allow"},
		{ID: "acceptForSession", Label: "Allow for session"},
		{ID: "decline", Label: "Deny"},
		{ID: "cancel", Label: "Cancel"},
	}
}

func approvalLabel(id string) string {
	switch id {
	case "accept":
		return "Allow"
	case "acceptForSession":
		return "Allow for session"
	case "decline":
		return "Deny"
	case "cancel":
		return "Cancel"
	case "acceptWithExecpolicyAmendment":
		return "Allow and remember this command"
	case "applyNetworkPolicyAmendment":
		return "Apply network policy"
	default:
		return id
	}
}

func firstInteractionText(values ...string) string {
	for _, value := range values {
		if value := strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}

// guardedResponse ensures one successfully written native response per prompt.
func guardedResponse(respond func(Response) error) func(context.Context, Response) error {
	var mu sync.Mutex
	resolved := false
	return func(ctx context.Context, response Response) error {
		if err := interactionContextError(ctx); err != nil {
			return err
		}
		mu.Lock()
		defer mu.Unlock()
		if resolved {
			return ErrInteractionResponded
		}
		if err := respond(response); err != nil {
			return err
		}
		resolved = true
		return nil
	}
}

func interactionContextError(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
		return nil
	}
}

func (r *Runtime) writeResponse(id json.RawMessage, result any) error {
	return r.write(map[string]any{"id": append(json.RawMessage(nil), id...), "result": result})
}

func (r *Runtime) writeRPCError(id json.RawMessage, message string) error {
	return r.write(map[string]any{
		"id": append(json.RawMessage(nil), id...),
		"error": map[string]any{
			"code":    -32000,
			"message": message,
		},
	})
}
