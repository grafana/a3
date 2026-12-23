package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/grafana/a3/internal/providers"
)

type RuntimeConfig struct {
	SkillCommand string
	Prompt       string
	// Images go after the text of Prompt, in the same user message.
	Images []providers.Image
	// PlanExitPermissionMode is the mode Claude Code takes when the user
	// approves its plan. Empty leaves the mode to Claude Code.
	PlanExitPermissionMode string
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
	// Answers answers each question of a question prompt, by question ID.
	Answers map[string]providers.QuestionAnswer
	// Feedback is the user's reason with a deny, for a prompt with
	// Interaction.Feedback.
	Feedback string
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
	// Questions are the questions of an AskUserQuestion prompt, of kind
	// "question".
	Questions []providers.Question
	// Plan is ExitPlanMode's plan.
	Plan string
	// Command is the shell command of a Bash prompt, whatever its display
	// name, empty for any other tool.
	Command string
	// Feedback reports a permission prompt whose deny takes Response.Feedback.
	Feedback bool
	Respond  func(context.Context, Response) error
	Canceled <-chan struct{}
}

type RuntimeCallbacks struct {
	Interaction func(Interaction)
	Error       func(error)
	// ContextUsage receives Claude Code's own split of the context window
	// after each result. When nil, a3 does not ask for it.
	ContextUsage func(providers.ContextUsage)
	// BackgroundOnly hears a result that answered every message while
	// Claude Code still runs background tasks: its reply ended, and the
	// input stays open for a steered message. It runs on the reader
	// goroutine.
	BackgroundOnly func()
}

// After each result, the runtime asks Claude Code for its context window, as /context
// shows it. Claude Code answers from its own count, without a model call. The input
// stays open until the answer or contextUsageTimeout.
const contextUsageRequestID = "a3-context-usage"

var contextUsageTimeout = 5 * time.Second

type permissionRequest struct {
	input map[string]any
	// callerInput marks AskUserQuestion-style prompts.
	callerInput bool
	// questions are the parsed questions of an AskUserQuestion prompt.

	questions []providers.Question
	// planExit marks the ExitPlanMode prompt.
	planExit   bool
	responding bool
	canceled   chan struct{}
}

type Runtime struct {
	stdin     io.WriteCloser
	config    RuntimeConfig
	callbacks RuntimeCallbacks

	writeMu sync.Mutex
	mu      sync.Mutex
	started bool
	ready   bool
	closing bool
	closed  bool
	active  int
	settled bool
	pending map[string]*permissionRequest
	queued  []string
	// contextPending holds the input open for a get_context_usage answer.
	contextPending bool
	// tasks is the task ID of each running subagent, by thread ID, and stops waits for the
	// answer to each stop_task request.
	tasks     map[string]string
	stops     map[string]chan error
	stopCount int
	// steers holds the steered messages Claude Code has not answered, by
	// UUID; they keep the input open. reportsProgress records that Claude
	// Code reports the progress of messages, progressChecked records that
	// Claude Code already started answering without reporting progress, and
	// steerWait wakes steers that arrive before initialize/first progress.

	steers          map[string]*steer
	reportsProgress bool
	progressChecked bool
	stopped         bool
	initFailed      bool
	steerWait       chan struct{}
	// cacheTTL is the prompt cache lifetime of the last result's request, which the next
	// context usage report carries.
	cacheTTL time.Duration
	// mcpRequests waits for the answers to MCPRequest, by request ID; they hold the input
	// open.
	mcpRequests map[string]chan mcpAnswer
	mcpCount    int
	// background is the task ID of each task that Claude Code runs in the
	// background, from its background_tasks_changed list. While one runs,
	// the input stays open after a result, so a message the user sends then
	// gets its own reply at once, as t3code sends it into its live query.

	background map[string]struct{}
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
		Type      string `json:"type"`
		RequestID string `json:"request_id"`
		// The task fields describe a subagent in a "system" record.
		Subtype   string `json:"subtype"`
		TaskID    string `json:"task_id"`
		ToolUseID string `json:"tool_use_id"`
		TaskType  string `json:"task_type"`
		// The prompt fields follow a user message's progress.
		CommandUUID      string   `json:"command_uuid"`
		State            string   `json:"state"`
		UserMessageUUIDs []string `json:"user_message_uuids"`
		// Tasks is the list of a background_tasks_changed record.
		Tasks []backgroundTaskEntry `json:"tasks"`
		// Usage is a result's token use.
		Usage    resultUsage `json:"usage"`
		Response struct {
			Subtype   string          `json:"subtype"`
			RequestID string          `json:"request_id"`
			Error     string          `json:"error"`
			Response  json.RawMessage `json:"response"`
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
		// A steer that Claude Code ended may be the last thing it waited for.
		if err := r.closeIfIdle(); err != nil {
			r.callbacks.Error(fmt.Errorf("close Claude input: %w", err))
		}
	case "system":
		r.observeTask(envelope.Subtype, envelope.TaskID, envelope.ToolUseID, envelope.TaskType)
		if changed, backgroundOnly := r.observeBackground(envelope.Subtype, envelope.TaskID, envelope.Tasks); changed {
			// The last background task may be what the input waited for.
			if err := r.closeIfIdle(); err != nil {
				r.callbacks.Error(fmt.Errorf("close Claude input: %w", err))
			}
			// A task that started after the result keeps the input open
			// too, so a waiting message can be sent now.
			if backgroundOnly && r.callbacks.BackgroundOnly != nil {
				r.callbacks.BackgroundOnly()
			}
		}
	case "control_response":
		if r.answerStop(envelope.Response.RequestID, envelope.Response.Subtype, envelope.Response.Error) {
			return
		}
		if r.answerMCPRequest(envelope.Response.RequestID, envelope.Response.Subtype, envelope.Response.Error, envelope.Response.Response) {
			return
		}
		if envelope.Response.RequestID == contextUsageRequestID {
			if envelope.Response.Subtype == "success" {
				r.reportContextUsage(envelope.Response.Response)
			}
			r.finishContextUsage()
			return
		}
		if envelope.Response.RequestID != "a3-initialize" {
			return
		}
		if envelope.Response.Subtype == "error" {
			r.mu.Lock()
			r.initFailed = true
			r.wakeSteersLocked()
			r.mu.Unlock()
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
		r.cacheTTL = envelope.Usage.promptCacheTTL()
		backgroundOnly := r.backgroundOnlyLocked()
		r.wakeSteersLocked()
		r.mu.Unlock()
		r.requestContextUsage()
		if err := r.closeIfIdle(); err != nil {
			r.callbacks.Error(fmt.Errorf("close Claude input: %w", err))
		}
		if backgroundOnly && r.callbacks.BackgroundOnly != nil {
			r.callbacks.BackgroundOnly()
		}
	}
}

// requestContextUsage asks for the context window. A failed write only loses
// the report.
func (r *Runtime) requestContextUsage() {
	if r.callbacks.ContextUsage == nil {
		return
	}
	r.mu.Lock()
	if r.closed || r.contextPending {
		r.mu.Unlock()
		return
	}
	r.contextPending = true
	r.mu.Unlock()
	err := r.writeJSON(map[string]any{
		"type":       "control_request",
		"request_id": contextUsageRequestID,
		"request":    map[string]any{"subtype": "get_context_usage"},
	})
	if err != nil {
		r.finishContextUsage()
		return
	}
	time.AfterFunc(contextUsageTimeout, r.finishContextUsage)
}

// finishContextUsage stops the wait for the answer and closes the input when
// the runtime is otherwise idle.
func (r *Runtime) finishContextUsage() {
	r.mu.Lock()
	pending := r.contextPending
	r.contextPending = false
	r.mu.Unlock()
	if !pending {
		return
	}
	if err := r.closeIfIdle(); err != nil {
		r.callbacks.Error(fmt.Errorf("close Claude input: %w", err))
	}
}

// resultUsage is the part of a result's usage that tells how long the
// prompt cache keeps the request: the tokens it wrote to the one-hour and
// to the five-minute cache.
type resultUsage struct {
	CacheCreation struct {
		OneHour     int `json:"ephemeral_1h_input_tokens"`
		FiveMinutes int `json:"ephemeral_5m_input_tokens"`
	} `json:"cache_creation"`
}

// promptCacheTTL is the cache lifetime the request wrote, or zero when it
// wrote none, as when the cache served the whole prompt.
func (u resultUsage) promptCacheTTL() time.Duration {
	switch {
	case u.CacheCreation.OneHour > 0:
		return time.Hour
	case u.CacheCreation.FiveMinutes > 0:
		return 5 * time.Minute
	default:
		return 0
	}
}

// reportContextUsage forwards the used categories of Claude Code's answer.
// Deferred tool schemas, the autocompact buffer and free space are not in
// the context window, so they are left out.
func (r *Runtime) reportContextUsage(raw json.RawMessage) {
	var answer struct {
		TotalTokens int `json:"totalTokens"`
		MaxTokens   int `json:"maxTokens"`
		Categories  []struct {
			ID     string `json:"id"`
			Tokens int    `json:"tokens"`
			Kind   string `json:"kind"`
		} `json:"categories"`
	}
	if json.Unmarshal(raw, &answer) != nil || answer.TotalTokens <= 0 {
		return
	}
	r.mu.Lock()
	ttl := r.cacheTTL
	r.mu.Unlock()
	usage := providers.ContextUsage{Used: answer.TotalTokens, Limit: answer.MaxTokens, PromptCacheTTL: ttl}
	for _, category := range answer.Categories {
		if category.Kind == "used" && category.Tokens > 0 {
			usage.Categories = append(usage.Categories, providers.ContextCategory{ID: category.ID, Tokens: category.Tokens})
		}
	}
	r.callbacks.ContextUsage(usage)
}

func (r *Runtime) handlePermission(id, toolName string, input map[string]any, threadID, title, displayName, description, decisionReason string) {
	if displayName == "" {
		displayName = toolName
	}
	// A shell command's prompt is the command itself, whatever its length, not
	// Claude's description of it, so the user approves exactly what runs.
	command := commandOf(toolName, input)
	if command != "" {
		title = command
	}
	if title == "" {
		title = firstNonEmpty(description, decisionReason)
	}
	if title == "" {
		// Claude sends no human-readable description with can_use_tool, so surface the tool
		// input in Prompt for approval UIs that must show what is being approved.
		title = compactToolInput(input)
	}
	if title == "" {
		title = "Allow " + toolName + "?"
	}

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	pending := &permissionRequest{
		input:       input,
		callerInput: isCallerInputTool(toolName),
		planExit:    toolName == "ExitPlanMode",
		canceled:    make(chan struct{}),
	}
	if pending.callerInput {
		pending.questions = askUserQuestions(input)
	}
	r.pending[id] = pending
	r.mu.Unlock()

	kind := "permission"
	choices := []Choice{{ID: "allow", Label: "Allow", PermissionEffect: "allow_once"}, {ID: "deny", Label: "Deny", PermissionEffect: "deny_once"}}
	switch {
	case len(pending.questions) > 0:
		// The caller answers AskUserQuestion's own questions.
		kind, choices = "question", nil
	case isCallerInputTool(toolName):
		kind = "selection"
		for i := range choices {
			choices[i].PermissionEffect = ""
		}
	}
	r.callbacks.Interaction(Interaction{
		ID: id, ThreadID: r.taskThread(threadID), Kind: kind, Title: displayName, Prompt: title,
		Choices: choices, Questions: pending.questions, Plan: planOf(toolName, input), Command: command, Feedback: kind == "permission",
		Respond: func(ctx context.Context, response Response) error {
			return r.respondPermission(ctx, id, response)
		},
		Canceled: pending.canceled,
	})
}

func isCallerInputTool(toolName string) bool {
	return toolName == "AskUserQuestion"
}

// compactToolInput is a It renders a bounded JSON view of a permission request's tool
// input for approval prompts. planOf is ExitPlanMode's plan, empty for any other tool.
func planOf(toolName string, input map[string]any) string {
	if toolName != "ExitPlanMode" {
		return ""
	}
	plan, _ := input["plan"].(string)
	return plan
}

// commandOf is the shell command of a Bash permission request, empty for any
// other tool.
func commandOf(toolName string, input map[string]any) string {
	if toolName != "Bash" {
		return ""
	}
	command, _ := input["command"].(string)
	if strings.TrimSpace(command) == "" {
		return ""
	}
	return command
}

func compactToolInput(input map[string]any) string {
	const maxPromptInputBytes = 2048
	if len(input) == 0 {
		return ""
	}
	data, err := json.Marshal(input)
	if err != nil || len(data) > maxPromptInputBytes {
		return ""
	}
	return string(data)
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
	case response.Cancel && pending.callerInput:
		// An unanswered caller question degrades to a tool denial so the turn continues
		// instead of being interrupted.
		responseData = map[string]any{"behavior": "deny", "message": "Cancelled by user"}
	case response.Cancel:
		responseData = map[string]any{"behavior": "deny", "message": "Cancelled by user", "interrupt": true}
	case len(pending.questions) > 0 && len(response.ChoiceIDs) == 0 && response.Text == "" &&
		providers.QuestionAnswersInvalid(pending.questions, response.Answers) == "":
		// The answers go back in the tool's input, as Claude Code's own dialog returns them.
		responseData = map[string]any{"behavior": "allow", "updatedInput": askUserAnswerInput(pending.input, response.Answers)}
	case len(response.ChoiceIDs) == 1 && response.ChoiceIDs[0] == "allow" && response.Text == "":
		responseData = map[string]any{"behavior": "allow", "updatedInput": pending.input}
		if pending.planExit && r.config.PlanExitPermissionMode != "" {
			// An approved plan continues in the mode the user chose for the chat, not in Claude
			// Code's default mode.
			responseData["updatedPermissions"] = []map[string]any{{
				"type": "setMode", "mode": r.config.PlanExitPermissionMode, "destination": "session",
			}}
		}
	case len(response.ChoiceIDs) == 1 && response.ChoiceIDs[0] == "deny" && response.Text == "" && response.Feedback != "":
		// The user's reason reaches Claude Code with the denial.
		responseData = map[string]any{"behavior": "deny", "message": "The user declined this tool call and said:\n" + response.Feedback}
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
	messages := make([]map[string]any, 0, len(r.queued)+1)
	if r.config.Prompt != "" {
		prompt := promptMessage(r.config.Prompt, r.config.Images, r.config.SkillCommand)
		// A UUID makes Claude Code report the prompt's progress, which shows that it can
		// steer.
		prompt["uuid"] = newMessageUUID()
		messages = append(messages, prompt)
	}
	for _, text := range r.queued {
		messages = append(messages, userMessage(text))
	}
	r.queued = nil
	r.ready = true
	r.active += len(messages)
	if len(messages) > 0 {
		r.settled = false
	}
	r.wakeSteersLocked()
	r.mu.Unlock()

	for index, message := range messages {
		if err := r.writeJSONLocked(message); err != nil {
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
	r.stopped = true
	r.active = 0
	r.contextPending = false
	r.background = nil
	lost := r.endSteersLocked(ErrTurnSettled)
	r.wakeSteersLocked()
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
	closeNow := r.ready && r.closing && r.active == 0 && !r.closed && !r.contextPending && len(r.steers) == 0 && len(r.mcpRequests) == 0 && len(r.background) == 0
	r.mu.Unlock()
	if !closeNow {
		return nil
	}

	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	r.mu.Lock()
	if r.closed || !r.ready || !r.closing || r.active != 0 || r.contextPending || len(r.steers) != 0 || len(r.mcpRequests) != 0 || len(r.background) != 0 {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	r.wakeSteersLocked()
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

func userMessage(text string, images ...providers.Image) map[string]any {
	return promptMessage(text, images, "")
}

func promptMessage(text string, images []providers.Image, skillCommand string) map[string]any {
	var content any = text

	if len(images) > 0 || skillCommand != "" {
		blocks := []map[string]any{{"type": "text", "text": text}}
		for _, image := range images {
			blocks = append(blocks, map[string]any{
				"type":   "image",
				"source": map[string]any{"type": "base64", "media_type": image.MediaType, "data": image.Data},
			})
		}
		if skillCommand != "" {
			blocks = append(blocks, map[string]any{"type": "text", "text": skillCommand})
		}
		content = blocks
	}
	return map[string]any{
		"type":               "user",
		"session_id":         "",
		"message":            map[string]any{"role": "user", "content": content},
		"parent_tool_use_id": nil,
	}
}
