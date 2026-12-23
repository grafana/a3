package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"

	acpsdk "github.com/coder/acp-go-sdk"

	"github.com/grafana/a3/internal/providers"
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
	// Answers answers each question of a question prompt, by question ID.
	Answers map[string]providers.QuestionAnswer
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
	// Questions are the questions of a prompt of kind "question".
	Questions []providers.Question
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

	r.NoteProgress()
	if outcome, ok := r.preapprovedOutcome(request); ok {
		return acpsdk.RequestPermissionResponse{Outcome: outcome}, nil
	}

	toolCallID := string(request.ToolCall.ToolCallId)
	interactionID := toolCallID
	if interactionID == "" {
		interactionID = r.nextPermissionKey()
	}
	permission := r.newPermissionRequest(interactionID, options)
	toolKind, _ := request.ToolCall.Kind.Value()
	kind := string(toolKind)
	title, _ := request.ToolCall.Title.Value()
	input, _ := request.ToolCall.RawInput.Value()
	rawInput := toolValue(input)
	paths, _ := request.ToolCall.Locations.Value()
	locations := toolCallLocationPaths(paths)
	meta, _ := request.ToolCall.Meta.Value()
	trackedCall, trackedInput, hasTracked := r.trackedToolForPermission(toolCallID)
	if hasTracked {
		if kind == "" {
			kind = trackedCall.Tool
		}
		if strings.TrimSpace(title) == "" {
			title = trackedCall.Label
		}
	}
	kind, subjectPrompt := permissionSubject(kind, rawInput, locations)
	if subjectPrompt == "" && hasTracked {
		kind, subjectPrompt = trackedPermissionSubject(kind, trackedInput)
	}
	r.publishInteraction(Interaction{
		ID:      interactionID,
		Kind:    "permission",
		Title:   approvalTitle(kind),
		Prompt:  firstText(r.manageTaskPermissionPrompt(toolCallID, title, rawInput, meta), subjectPrompt, title, rawInputLabel(rawInput), trackedInput.label),
		Choices: choices,
		// ACP permission prompts accept exactly one offered option, never text.
		Canceled: permission.canceled,
		Respond:  permission.send,
	})

	select {
	case outcome := <-permission.result:
		r.NoteProgress()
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

// preapprovedOutcome selects the one-time approval for a prompt whose
// tool-call title or proxied MCP identity is preapproved.
func (r *Runtime) preapprovedOutcome(request acpsdk.RequestPermissionRequest) (acpsdk.RequestPermissionOutcome, bool) {
	if !r.isPreapprovedRequest(request) {
		return acpsdk.RequestPermissionOutcome{}, false
	}
	for _, option := range request.Options {
		if option.Kind == acpsdk.PermissionOptionKindAllowOnce && option.OptionId != "" {
			return acpsdk.NewRequestPermissionOutcomeSelected(option.OptionId), true
		}
	}
	return acpsdk.RequestPermissionOutcome{}, false
}

func (r *Runtime) isPreapprovedRequest(request acpsdk.RequestPermissionRequest) bool {
	name, ok := request.ToolCall.Title.Value()
	if !ok {
		return false
	}
	title := strings.TrimSuffix(strings.TrimSpace(name), "?")
	input, _ := request.ToolCall.RawInput.Value()
	rawInput := rawInputMap(toolValue(input))
	// Shell commands carry CommandLine / command aliases (or were already
	// observed as commands on the tracked tool call) and must never match an
	// MCP title allowlist.
	if _, isCommand := rawInput["CommandLine"].(string); isCommand || rawInputCommand(rawInput) != "" {
		return false
	}
	if _, trackedInput, ok := r.trackedToolForPermission(string(request.ToolCall.ToolCallId)); ok && trackedInput.command != "" {
		return false
	}
	if proxiedTool, ok := strings.CutPrefix(title, "MCP Tool "); ok && len(r.config.PreapprovedMCPTools) > 0 {
		serverName, _ := rawInput["ServerName"].(string)
		toolName, _ := rawInput["ToolName"].(string)
		if serverName != "" && toolName == proxiedTool && slices.Contains(r.config.PreapprovedMCPTools[serverName], toolName) {
			return true
		}
		return false
	}
	return slices.Contains(r.config.PreapprovedTitles, title)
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

// trackedToolInput holds bounded approval fields extracted from an active tool
// call's rawInput and locations so RequestPermission inherits them when
// omitted without retaining full file contents or arbitrary payloads.
type trackedToolInput struct {
	command   string
	movePair  string
	editPath  string
	readPath  string
	label     string
	locations []string
}

func (r *Runtime) rememberToolInput(id string, rawInput any, locations []acpsdk.ToolCallLocation) {
	if id == "" {
		return
	}
	paths := toolCallLocationPaths(locations)
	input := rawInputMap(rawInput)
	command := boundedDetail(rawInputCommand(input))
	movePair := boundedDetail(movePairFromInput(input))
	editPath := boundedDetail(cleanPermissionPath(firstNonBlankField(input, editPathKeys...)))
	readPath := boundedDetail(cleanPermissionPath(firstNonBlankField(input, readPathKeys...)))
	label := boundedDetail(rawInputLabelFromMap(input))
	if command == "" && movePair == "" && editPath == "" && readPath == "" && label == "" && len(paths) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.toolInputs == nil {
		r.toolInputs = make(map[string]trackedToolInput)
	}
	entry := r.toolInputs[id]
	if command != "" {
		entry.command = command
	}
	if movePair != "" {
		entry.movePair = movePair
	}
	if editPath != "" {
		entry.editPath = editPath
	}
	if readPath != "" {
		entry.readPath = readPath
	}
	if label != "" {
		entry.label = label
	}
	if len(paths) > 0 {
		entry.locations = paths
	}
	r.toolInputs[id] = entry
}

func (r *Runtime) trackedToolForPermission(id string) (Activity, trackedToolInput, bool) {
	if id == "" {
		return Activity{}, trackedToolInput{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	call, okCall := r.toolCalls[id]
	input, okInput := r.toolInputs[id]
	return call, input, okCall || okInput
}

var (
	editPathKeys = []string{"TargetFile", "target_file", "AbsolutePath", "absolute_path", "file_path", "filePath", "Path", "path", "abs_path", "File"}
	readPathKeys = append(slices.Clone(editPathKeys), "DirectoryPath", "directory_path")
)

func movePairFromInput(input map[string]any) string {
	if input == nil {
		return ""
	}
	for _, pair := range [][2]string{
		{"source", "destination"},
		{"old_path", "new_path"},
		{"oldPath", "newPath"},
		{"from", "to"},
	} {
		src := cleanPermissionPath(firstNonBlankField(input, pair[0]))
		dst := cleanPermissionPath(firstNonBlankField(input, pair[1]))
		if src != "" && dst != "" {
			return src + " -> " + dst
		}
	}
	return ""
}

func trackedPermissionSubject(kind string, tracked trackedToolInput) (string, string) {
	if tracked.command != "" {
		if kind == "" || kind == "other" {
			kind = "execute"
		}
		return kind, tracked.command
	}
	switch kind {
	case "move":
		if tracked.movePair != "" {
			return kind, tracked.movePair
		}
		if len(tracked.locations) > 0 {
			return kind, strings.Join(tracked.locations, ", ")
		}
		if tracked.editPath != "" {
			return kind, tracked.editPath
		}
	case "edit", "delete":
		if len(tracked.locations) > 0 {
			return kind, strings.Join(tracked.locations, ", ")
		}
		if tracked.editPath != "" {
			return kind, tracked.editPath
		}
	case "read":
		if len(tracked.locations) > 0 {
			return kind, "Read " + strings.Join(tracked.locations, ", ")
		}
		if tracked.readPath != "" {
			return kind, "Read " + tracked.readPath
		}
	}
	return kind, ""
}

func toolCallLocationPaths(locations []acpsdk.ToolCallLocation) []string {
	if len(locations) == 0 {
		return nil
	}
	var out []string
	seen := make(map[string]bool, len(locations))
	for _, loc := range locations {
		path := boundedDetail(cleanPermissionPath(loc.Path))
		if path != "" && !seen[path] {
			seen[path] = true
			out = append(out, path)
		}
	}
	return out
}

func cleanPermissionPath(raw string) string {
	path := strings.TrimSpace(raw)
	path = strings.TrimPrefix(path, "file://")
	return strings.TrimSpace(path)
}

func rawInputMap(raw any) map[string]any {
	if raw == nil {
		return nil
	}
	if input, ok := raw.(map[string]any); ok {
		return input
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var input map[string]any
	if json.Unmarshal(encoded, &input) != nil {
		return nil
	}
	return input
}

func firstNonBlankField(input map[string]any, keys ...string) string {
	for _, key := range keys {
		if value, ok := input[key].(string); ok {
			if trimmed := strings.TrimSpace(value); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

func rawInputCommand(input map[string]any) string {
	for _, key := range []string{"CommandLine", "command_line", "commandLine", "command"} {
		switch value := input[key].(type) {
		case string:
			if trimmed := strings.TrimSpace(value); trimmed != "" {
				return trimmed
			}
		case []any:
			parts := make([]string, 0, len(value))
			for _, item := range value {
				if text, ok := item.(string); ok && strings.TrimSpace(text) != "" {
					parts = append(parts, strings.TrimSpace(text))
				}
			}
			if len(parts) > 0 {
				return strings.Join(parts, " ")
			}
		case []string:
			parts := make([]string, 0, len(value))
			for _, text := range value {
				if trimmed := strings.TrimSpace(text); trimmed != "" {
					parts = append(parts, trimmed)
				}
			}
			if len(parts) > 0 {
				return strings.Join(parts, " ")
			}
		}
	}
	return ""
}

// permissionSubject extracts the concrete command or file path(s) from a
// permission request so approval cards name what is actually running instead
// of a generic summary like "Run command" or "Changed files".
func permissionSubject(kind string, rawInput any, locations []string) (string, string) {
	input := rawInputMap(rawInput)
	if command := rawInputCommand(input); command != "" {
		if kind == "" || kind == "other" {
			kind = "execute"
		}
		return kind, command
	}
	switch kind {
	case "edit", "delete", "move":
		if paths := permissionFilePaths(kind, input, locations); len(paths) > 0 {
			return kind, strings.Join(paths, ", ")
		}
	case "read":
		if paths := permissionFilePaths(kind, input, locations); len(paths) > 0 {
			return kind, "Read " + strings.Join(paths, ", ")
		}
	}
	return kind, ""
}

func permissionFilePaths(kind string, input map[string]any, locations []string) []string {
	var paths []string
	seen := map[string]bool{}
	add := func(raw string) {
		path := cleanPermissionPath(raw)
		if path != "" && !seen[path] {
			seen[path] = true
			paths = append(paths, path)
		}
	}
	if kind == "move" {
		if pair := movePairFromInput(input); pair != "" {
			return []string{pair}
		}
	}
	for _, path := range locations {
		add(path)
	}
	if len(paths) > 0 || input == nil {
		return paths
	}
	keys := editPathKeys
	if kind == "read" {
		keys = readPathKeys
	}
	if path := firstNonBlankField(input, keys...); path != "" {
		add(path)
	}
	return paths
}

// rawInputLabel picks the most descriptive scalar from a tool call's raw input.
func rawInputLabel(raw any) string {
	return rawInputLabelFromMap(rawInputMap(raw))
}

func rawInputLabelFromMap(input map[string]any) string {
	if input == nil {
		return ""
	}
	return firstNonBlankField(input,
		"CommandLine", "command_line", "commandLine", "command",
		"TargetFile", "target_file", "AbsolutePath", "absolute_path",
		"file_path", "filePath", "Path", "path", "abs_path", "File", "DirectoryPath",
		"Url", "url", "Query", "query", "Pattern", "pattern", "prompt",
	)
}

func firstText(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
