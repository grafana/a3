// Package claude implements Claude CLI command construction and stream parsing.
package claude

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/grafana/a3/internal/providers"
)

const maxActivityDetailBytes = 2048

// Build returns the Claude CLI command for req.
func Build(req providers.Request) (providers.CommandSpec, error) {
	if err := rejectManagedArgs(req.ExtraArgs, "--print", "-p", "--output-format", "--input-format", "--verbose", "--include-partial-messages", "--permission-prompt-tool"); err != nil {
		return providers.CommandSpec{}, err
	}
	args := []string{}
	if req.Continuation != "" {
		args = append(args, "--resume", req.Continuation)
	}
	args = append(args, "--print", "--output-format", "stream-json", "--verbose", "--include-partial-messages", "--input-format", "stream-json", "--permission-prompt-tool", "stdio")
	args = append(args, req.ExtraArgs...)
	return providers.CommandSpec{
		Path:    commandPath(req, "A3_CLAUDE_BIN", "claude"),
		Args:    args,
		Env:     req.Env,
		Workdir: req.Workdir,
	}, nil
}

type envelope struct {
	Type      string          `json:"type"`
	Subtype   string          `json:"subtype"`
	SessionID string          `json:"session_id"`
	IsError   bool            `json:"is_error"`
	Result    string          `json:"result"`
	Error     json.RawMessage `json:"error"`
	// Errors are a failed result's reasons, such as "No conversation found
	// with session ID: …" for a resume of a session Claude Code no longer has.
	Errors []string `json:"errors"`
	// ParentToolUseID names the Agent or Task call whose subagent wrote the
	// record; nil for the main session.
	ParentToolUseID *string `json:"parent_tool_use_id"`
	// The task fields describe a subagent's lifecycle in a "system" record.
	ToolUseID    string `json:"tool_use_id"`
	TaskType     string `json:"task_type"`
	SubagentType string `json:"subagent_type"`
	Description  string `json:"description"`
	Prompt       string `json:"prompt"`
	Status       string `json:"status"`
	Summary      string `json:"summary"`
	// A subagent's task_notification carries usage or summary_is_report and
	// a shell command's does not; neither names its task_type.
	Usage           json.RawMessage `json:"usage"`
	SummaryIsReport *bool           `json:"summary_is_report"`
	// IsBackgrounded marks a task_started of work that runs on after the
	// call that started it, such as a Bash call with run_in_background.
	IsBackgrounded bool `json:"is_backgrounded"`
	Event          struct {
		Type  string `json:"type"`
		Index int    `json:"index"`
		Delta struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Thinking string `json:"thinking"`
		} `json:"delta"`
		ContentBlock contentBlock `json:"content_block"`
	} `json:"event"`
	Message message `json:"message"`
	// ToolUseMeta is how Claude Code shows the tool calls of an "assistant"
	// record.
	ToolUseMeta []toolUseMeta `json:"tool_use_meta"`
}

type message struct {
	Role    string        `json:"role"`
	Content messageBlocks `json:"content"`
}

// UnmarshalJSON ignores a plain text message. Claude Code's system records, such as
// permission_denied, carry their notice as a string message.  Malformed records must
// not leak raw protocol JSON into reply text.
func (m *message) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '"' {
		*m = message{}
		return nil
	}
	type plain message
	return json.Unmarshal(data, (*plain)(m))
}

// messageBlocks is a message's content. Claude Code also sends user messages whose
// content is plain text, such as the summary it inserts after a compaction; that text
// is not a block a3 reports.  Malformed records must not leak raw protocol JSON into
// reply text.
type messageBlocks []contentBlock

func (b *messageBlocks) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '"' {
		*b = nil
		return nil
	}
	var blocks []contentBlock
	if err := json.Unmarshal(data, &blocks); err != nil {
		return err
	}
	*b = blocks
	return nil
}

type contentBlock struct {
	Type      string         `json:"type"`
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	Text      string         `json:"text"`
	Input     map[string]any `json:"input"`
	ToolUseID string         `json:"tool_use_id"`
	IsError   bool           `json:"is_error"`
	Content   any            `json:"content"`
}

// Parse interprets one Claude stream-json record.
func Parse(data string) providers.StreamEvent {
	var native envelope
	if err := json.Unmarshal([]byte(data), &native); err != nil || native.Type == "" {
		return providers.StreamEvent{}
	}
	event := providers.StreamEvent{Recognized: true, Continuation: native.SessionID}
	if native.ParentToolUseID != nil && *native.ParentToolUseID != "" {
		return parseSubagent(native, *native.ParentToolUseID, event)
	}
	switch native.Type {
	case "system":
		event.Threads, event.Text = subagentLifecycle(native)
		event.Activities = backgroundTask(native)
	case "stream_event":
		if native.Event.Type == "content_block_delta" && native.Event.Delta.Type == "text_delta" && native.Event.Delta.Text != "" {
			event.Text = append(event.Text, providers.TextFragment{ID: "agent", Delta: native.Event.Delta.Text})
		}
		// thinking text, which Claude Code streams when it runs with --thinking-display
		// summarized.
		if native.Event.Type == "content_block_delta" && native.Event.Delta.Type == "thinking_delta" && native.Event.Delta.Thinking != "" {
			event.Reasoning = append(event.Reasoning, providers.ReasoningFragment{
				ID: fmt.Sprintf("thinking-%d", native.Event.Index), Delta: native.Event.Delta.Thinking,
			})
		}
		if native.Event.Type == "content_block_start" && native.Event.ContentBlock.Type == "tool_use" {
			block := native.Event.ContentBlock
			event.Activities = append(event.Activities, toolActivity("claude:"+block.ID, block.Name, block.Input, "running"))
		}
	case "assistant":
		if text := messageText(native.Message.Role, native.Message.Content); text != "" {
			event.Text = append(event.Text, providers.TextFragment{ID: "agent", Text: text, Complete: true})
		}
		event.Activities = append(event.Activities, messageActivities("claude:", native.Message.Content)...)
		showToolUses("claude:", event.Activities, native.ToolUseMeta)
	case "user":
		event.Activities = append(event.Activities, messageActivities("claude:", native.Message.Content)...)
	case "result":
		if native.Result != "" {
			event.Text = append(event.Text, providers.TextFragment{ID: "agent", Text: native.Result, Complete: true, Summary: true})
		}
		if native.IsError {
			detail := firstNonEmpty(errorDetail(native.Error), strings.Join(native.Errors, "; "), native.Result, native.Subtype)
			if detail == "" {
				event.Err = fmt.Errorf("claude result failed")
			} else {
				event.Err = fmt.Errorf("claude result failed: %s", detail)
			}
		}
	}
	return event
}

// parseSubagent attributes a subagent's record to its thread, which is
// named by the Agent or Task call that started it. The subagent's text stays
// out of the main reply.
func parseSubagent(native envelope, threadID string, event providers.StreamEvent) providers.StreamEvent {
	switch native.Type {
	case "stream_event":
		if native.Event.Type == "content_block_delta" && native.Event.Delta.Type == "text_delta" && native.Event.Delta.Text != "" {
			event.Text = append(event.Text, providers.TextFragment{ID: "agent:" + threadID, ThreadID: threadID, Delta: native.Event.Delta.Text})
		}
		if native.Event.Type == "content_block_start" && native.Event.ContentBlock.Type == "tool_use" {
			block := native.Event.ContentBlock
			event.Activities = append(event.Activities, toolActivity("claude:"+block.ID, block.Name, block.Input, "running"))
		}
	case "assistant":
		if text := messageText(native.Message.Role, native.Message.Content); text != "" {
			event.Text = append(event.Text, providers.TextFragment{ID: "agent:" + threadID, ThreadID: threadID, Text: text, Complete: true})
		}
		event.Activities = append(event.Activities, messageActivities("claude:", native.Message.Content)...)
		showToolUses("claude:", event.Activities, native.ToolUseMeta)
	case "user":
		// The first user record is the task the parent gave; the Agent call's
		// input already holds it.
		event.Activities = append(event.Activities, messageActivities("claude:", native.Message.Content)...)
	}
	for i := range event.Activities {
		event.Activities[i].ThreadID = threadID
	}
	return event
}

// subagentLifecycle reads Claude Code's task records: task_started opens a
// subagent's thread, task_progress tells its latest step, and
// task_notification ends it. The notification's summary is the subagent's
// final report, which Claude Code does not stream as the subagent's own
// message. Background shell commands are tasks too, but not threads; see
// backgroundTask.
func subagentLifecycle(native envelope) ([]providers.Thread, []providers.TextFragment) {
	if native.ToolUseID == "" || (native.TaskType != "" && !isAgentTask(native.TaskType)) {
		return nil, nil
	}
	switch native.Subtype {
	case "task_started":
		if native.TaskType == "" && native.SubagentType == "" {
			return nil, nil
		}
		return []providers.Thread{{ID: native.ToolUseID, Status: "running", Title: native.Description, Prompt: native.Prompt}}, nil
	case "task_progress":
		// A progress record names no task_type, and other tasks, such as a
		// workflow, report progress too. Its description is the subagent's
		// latest step, or its task when it has taken none yet.
		progress := cmp.Or(strings.TrimSpace(native.Description), strings.TrimSpace(native.Summary))
		if progress == "" {
			return nil, nil
		}
		return []providers.Thread{{ID: native.ToolUseID, Status: "running", Progress: progress, KnownOnly: true}}, nil
	case "task_notification":
		if native.TaskType == "" && len(native.Usage) == 0 && native.SummaryIsReport == nil {
			// A shell command's notification, or a stopped subagent's, which
			// also has no usage. Its summary is the task's description, not a
			// report.
			return []providers.Thread{{ID: native.ToolUseID, Status: taskStatus(native.Status), KnownOnly: true}}, nil
		}
		thread := providers.Thread{ID: native.ToolUseID, Status: taskStatus(native.Status)}
		if strings.TrimSpace(native.Summary) == "" {
			return []providers.Thread{thread}, nil
		}
		// The stream adds a record's text before its thread updates, so the
		// report is in the thread before it ends.
		return []providers.Thread{thread}, []providers.TextFragment{{
			ID: "agent:" + native.ToolUseID, ThreadID: native.ToolUseID, Text: native.Summary, Complete: true,
		}}
	default:
		return nil, nil
	}
}

// backgroundActivityPrefix starts the activity ID of a background task. The
// Bash call that started the task has the task's tool use ID with the
// "claude:" prefix, and that call ends while the task runs on.
const backgroundActivityPrefix = "claude:background:"

// backgroundTask reads the task records of work that is not a subagent,
// such as a shell command that runs in the background: task_started opens a
// command activity that runs on after its Bash call returns, and
// task_notification ends it. Claude Code also starts a task for a
// foreground command, which is not work of its own. A notification names no
// task_type, so its update applies only to a background activity that runs.
func backgroundTask(native envelope) []providers.Activity {
	if native.ToolUseID == "" || isAgentTask(native.TaskType) {
		return nil
	}
	id := backgroundActivityPrefix + native.ToolUseID
	switch native.Subtype {
	case "task_started":
		if native.TaskType == "" || !native.IsBackgrounded {
			return nil
		}
		return []providers.Activity{{
			ID: id, Kind: "command", Status: "running", Label: cmp.Or(native.Description, native.TaskType),
			Background: true, StartedBy: "claude:" + native.ToolUseID,
		}}
	case "task_notification":
		if len(native.Usage) > 0 || native.SummaryIsReport != nil {
			return nil
		}
		return []providers.Activity{{ID: id, Status: taskStatus(native.Status), KnownOnly: true}}
	default:
		return nil
	}
}

func isAgentTask(taskType string) bool {
	return taskType == "local_agent" || taskType == "remote_agent"
}

func taskStatus(status string) string {
	switch status {
	case "completed":
		return "completed"
	case "failed", "error":
		return "failed"
	case "stopped", "killed", "cancelled", "canceled":
		return "stopped"
	default:
		return "running"
	}
}

func messageText(role string, blocks []contentBlock) string {
	if role != "" && role != "assistant" {
		return ""
	}
	text := ""
	for _, block := range blocks {
		if block.Type == "" || block.Type == "text" {
			text += block.Text
		}
	}
	return text
}

func messageActivities(prefix string, blocks []contentBlock) []providers.Activity {
	var activities []providers.Activity
	for _, block := range blocks {
		switch block.Type {
		case "tool_use":
			activity := toolActivity(prefix+block.ID, block.Name, block.Input, "running")
			activity.MCP = mcpCallOfUse(block.Name, block.Input)
			activities = append(activities, activity)
		case "tool_result":
			status := "completed"
			if block.IsError {
				status = "failed"
			}
			activities = append(activities, providers.Activity{
				ID: prefix + block.ToolUseID, Status: status, Detail: boundedDetail(toolResultText(block.Content)),
				// The call's name came with its tool_use; the host pairs them by ID.
				MCP: mcpResultOf(block),
			})
		}
	}
	return activities
}

func commandPath(req providers.Request, envKey, fallback string) string {
	if req.CommandPath != "" {
		return req.CommandPath
	}
	if value := os.Getenv(envKey); value != "" {
		return value
	}
	return fallback
}

func rejectManagedArgs(args []string, names ...string) error {
	for _, arg := range args {
		for _, name := range names {
			if arg == name || strings.HasPrefix(arg, name+"=") {
				return fmt.Errorf("provider transport flag %q is managed by a3", arg)
			}
		}
	}
	return nil
}

func toolActivity(id, name string, input map[string]any, status string) providers.Activity {
	if name == "TodoWrite" {
		return todoActivity(id, input, status)
	}
	// a TaskCreate, TaskUpdate or TaskList call changes the task list, which
	// TaskList.Observe adds once the call succeeds.
	if taskTools[name] {
		label := firstString(input, "subject", "taskId")
		return providers.Activity{ID: id, Kind: providers.TaskListKind, Status: status, Label: cmp.Or(label, name), Tool: name}
	}
	kind := classifyTool(name)
	// pattern names a Grep or Glob, and description a Task, better than its long prompt.
	label := firstString(input, "command", "file_path", "path", "pattern", "query", "url", "description", "prompt")
	if label == "" {
		label = name
	}
	detail := ""
	if len(input) > 0 {
		detail = boundedDetail(input)
	}
	return providers.Activity{ID: id, Kind: kind, Status: status, Label: label, Detail: detail, Tool: name, Diff: editDiff(name, input)}
}

// todoActivity is a TodoWrite call as the task list. The stream's start of the
// call has no input yet; it is a tasks row with no list until the message
// gives one.
func todoActivity(id string, input map[string]any, status string) providers.Activity {
	todos, _ := input["todos"].([]any)
	steps := make([]providers.TaskStep, 0, len(todos))
	for _, raw := range todos {
		todo, _ := raw.(map[string]any)
		text, _ := todo["content"].(string)
		native, _ := todo["status"].(string)
		if taskStatus, ok := providers.TaskStatus(native); ok {
			steps = append(steps, providers.TaskStep{Text: text, Status: taskStatus})
		}
	}
	if activity, ok := providers.TaskListActivity(id, status, steps); ok {
		activity.Tool = "TodoWrite"
		return activity
	}
	return providers.Activity{ID: id, Kind: providers.TaskListKind, Status: status, Label: "Update the task list", Tool: "TodoWrite"}
}

func classifyTool(name string) string {
	name = strings.ToLower(name)
	switch {
	case containsAny(name, "bash", "shell", "command", "exec"):
		return "command"
	case containsAny(name, "edit", "write", "patch", "file_change"):
		return "file-change"
	case containsAny(name, "websearch", "web_search", "webfetch", "web_fetch"):
		return "web-search"
	case containsAny(name, "task", "agent", "delegate"):
		return "delegated-agent"
	case strings.Contains(name, "image"):
		return "image"
	default:
		return "tool"
	}
}

func containsAny(value string, values ...string) bool {
	for _, candidate := range values {
		if strings.Contains(value, candidate) {
			return true
		}
	}
	return false
}

func firstString(values map[string]any, keys ...string) string {
	for _, key := range keys {
		if value, ok := values[key].(string); ok && value != "" {
			return value
		}
	}
	return ""
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// toolResultText is the text of a tool result whose content is a list of
// blocks, such as a subagent's report, so the chat shows the text and not
// the blocks as JSON. Claude Code wraps a subagent's report in its own
// notes: the tools the subagent used before it, and its usage after it.
// Other content is returned unchanged.
func toolResultText(content any) any {
	blocks, ok := content.([]any)
	if !ok {
		return content
	}
	var texts []string
	for _, raw := range blocks {
		block, ok := raw.(map[string]any)
		if !ok || block["type"] != "text" {
			return content
		}
		text, ok := block["text"].(string)
		if !ok {
			return content
		}
		texts = append(texts, text)
	}
	text := strings.Join(texts, "\n")
	text = claudeCodeNote.ReplaceAllString(text, "")
	if report, ok := subagentReport(text); ok {
		return report
	}
	return strings.TrimSpace(text)
}

// claudeCodeNote matches the notes that Claude Code adds around a subagent's
// report.
var claudeCodeNote = regexp.MustCompile(`(?s)<tools-used-before-summary>.*?</tools-used-before-summary>|<usage>.*?</usage>`)

// subagentReport is the report inside Claude Code's hand-back frame: the
// lines after "The report follows:", which the frame indents, up to its
// agentId line. ok is false when text has no such frame.
func subagentReport(text string) (string, bool) {
	_, rest, found := strings.Cut(text, "The report follows:")
	if !found {
		return "", false
	}
	var lines []string
	for _, line := range strings.Split(rest, "\n") {
		if strings.HasPrefix(line, "agentId:") {
			break
		}
		lines = append(lines, strings.TrimPrefix(line, "  "))
	}
	report := strings.TrimSpace(strings.Join(lines, "\n"))
	return report, report != ""
}

func boundedDetail(value any) string {
	if value == nil {
		return ""
	}
	var detail string
	if text, ok := value.(string); ok {
		detail = text
	} else if encoded, err := json.Marshal(value); err == nil {
		detail = string(encoded)
	}
	if len(detail) <= maxActivityDetailBytes {
		return detail
	}
	end := maxActivityDetailBytes
	for end > 0 && !utf8.ValidString(detail[:end]) {
		end--
	}
	return detail[:end] + "…"
}

func errorDetail(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var message string
	if json.Unmarshal(raw, &message) == nil {
		return message
	}
	var object struct {
		Message string `json:"message"`
		Error   string `json:"error"`
	}
	if json.Unmarshal(raw, &object) == nil {
		if detail := firstNonEmpty(object.Message, object.Error); detail != "" {
			return detail
		}
	}
	var value any
	if json.Unmarshal(raw, &value) == nil {
		return boundedDetail(value)
	}
	return ""
}
