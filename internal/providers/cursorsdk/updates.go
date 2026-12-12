package cursorsdk

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/grafana/a3/internal/providers"
)

// update is the SDK's InteractionUpdate. Each type fills its own fields.
type update struct {
	Type string `json:"type"`
	// text-delta, thinking-delta
	Text string `json:"text,omitempty"`
	// tool-call-started, partial-tool-call, tool-call-completed,
	// tool-call-delta
	CallID   string    `json:"callId,omitempty"`
	ToolCall *toolCall `json:"toolCall,omitempty"`
	// tool-call-delta: the update of the subagent that the task call CallID
	// started.
	TaskUpdate *update `json:"taskUpdate,omitempty"`
}

// The update types the runtime reads. The SDK sends more, such as token
// counts and step boundaries, which carry nothing for the user.
const (
	updateTextDelta         = "text-delta"
	updateThinkingDelta     = "thinking-delta"
	updateThinkingCompleted = "thinking-completed"
	updateToolCallStarted   = "tool-call-started"
	updatePartialToolCall   = "partial-tool-call"
	updateToolCallCompleted = "tool-call-completed"
	updateToolCallDelta     = "tool-call-delta"
	updateStepCompleted     = "step-completed"
)

// toolCall is the SDK's ToolCall: a type, its arguments, and its result once
// it completes.
type toolCall struct {
	Type   string          `json:"type"`
	Args   json.RawMessage `json:"args,omitempty"`
	Result *toolResult     `json:"result,omitempty"`
}

type toolResult struct {
	// Status is "success" or "error".
	Status string          `json:"status"`
	Value  json.RawMessage `json:"value,omitempty"`
	Error  json.RawMessage `json:"error,omitempty"`
}

// The tool call types with their own activity.
const (
	toolShell         = "shell"
	toolWrite         = "write"
	toolEdit          = "edit"
	toolDelete        = "delete"
	toolRead          = "read"
	toolLs            = "ls"
	toolGlob          = "glob"
	toolGrep          = "grep"
	toolSemSearch     = "semSearch"
	toolMCP           = "mcp"
	toolCreatePlan    = "createPlan"
	toolUpdateTodos   = "updateTodos"
	toolTask          = "task"
	toolGenerateImage = "generateImage"
)

const (
	maxDetailBytes        = 2048
	maxCommandOutputBytes = 16 << 10
)

var ansiEscape = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)

// toolArgs holds the arguments the activities read, of every tool type.
type toolArgs struct {
	Command     string          `json:"command"`
	Path        string          `json:"path"`
	Pattern     string          `json:"pattern"`
	GlobPattern string          `json:"globPattern"`
	Query       string          `json:"query"`
	ToolName    string          `json:"toolName"`
	Provider    string          `json:"providerIdentifier"`
	Arguments   json.RawMessage `json:"args"`
	Plan        string          `json:"plan"`
	Description string          `json:"description"`
	Prompt      string          `json:"prompt"`
	Todos       []struct {
		Content string `json:"content"`
		Status  string `json:"status"`
	} `json:"todos"`
}

type shellValue struct {
	ExitCode int    `json:"exitCode"`
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
}

// toolActivity maps one tool call to an activity. completed reports the
// call's last update. A createPlan call maps to a plan activity whose label
// is the plan; the caller shows it as the proposed plan.
func toolActivity(id string, call toolCall, completed bool) Activity {
	var args toolArgs
	_ = json.Unmarshal(call.Args, &args)
	activity := Activity{ID: id, Status: toolStatus(call, completed), Tool: call.Type, Kind: "tool", Label: call.Type}
	switch call.Type {
	case toolShell:
		activity.Kind, activity.Label = "command", args.Command
		if completed {
			activity.Detail = shellOutput(call.Result)
			activity.ExitCode = shellExitCode(call.Result)
		}
	case toolWrite, toolEdit, toolDelete:
		activity.Kind, activity.Label = "file-change", args.Path
		if completed {
			activity.Diff = editResultDiff(args.Path, call.Result)
		}
	case toolRead:
		activity.Label = "Read " + args.Path
	case toolLs:
		activity.Label = "List " + args.Path
	case toolGlob:
		activity.Label = "Find " + args.GlobPattern
	case toolGrep:
		activity.Label = "Search " + args.Pattern
	case toolSemSearch:
		activity.Label = "Search " + args.Query
	case toolMCP:
		// The tool name keeps its server, as other CLIs name an MCP tool, so
		// the caller can tell its own server's tools apart.
		activity.Tool = args.Provider + "-" + args.ToolName
		activity.Label = args.ToolName
		activity.Detail = boundedDetail(rawDetail(args.Arguments))
	case toolCreatePlan:
		activity.Kind, activity.Label = "plan", strings.TrimSpace(args.Plan)
	case toolUpdateTodos:
		// the to-dos are the task list. The call's arguments may hold only the changed to-
		// dos; its success holds the whole list, so only a finished call gives the list.
		activity.Kind, activity.Label = providers.TaskListKind, "Update the task list"
		if completed && call.Result != nil && call.Result.Status == "success" {
			var listed toolArgs
			if json.Unmarshal(call.Result.Value, &listed) == nil {
				if tasks, ok := providers.TaskListActivity(id, activity.Status, todoSteps(listed)); ok {
					activity.Label, activity.Detail = tasks.Label, tasks.Detail
				} else {
					activity.Detail = "[]"
				}
			}
		}
	case toolTask:
		activity.Kind, activity.Label, activity.Detail = "delegated-agent", args.Description, boundedDetail(args.Prompt)
	case toolGenerateImage:
		activity.Kind, activity.Label = "image", args.Description
	}
	return activity
}

// toolStatus reads a call's status: running until its last update, then
// failed when its result is an error, or a shell command exits non-zero.
func toolStatus(call toolCall, completed bool) string {
	if !completed {
		return "running"
	}
	if call.Result == nil || call.Result.Status == "error" {
		return "failed"
	}
	if call.Type == toolShell {
		var value shellValue
		if json.Unmarshal(call.Result.Value, &value) == nil && value.ExitCode != 0 {
			return "failed"
		}
	}
	return "completed"
}

// shellExitCode is a finished shell command's exit code, or nil when the
// call failed before the command ran.
func shellExitCode(result *toolResult) *int {
	if result == nil || result.Status != "success" {
		return nil
	}
	var value shellValue
	if json.Unmarshal(result.Value, &value) != nil {
		return nil
	}
	return &value.ExitCode
}

func shellOutput(result *toolResult) string {
	if result == nil {
		return ""
	}
	if result.Status != "success" {
		return boundedDetail(errorText(result.Error))
	}
	var value shellValue
	if json.Unmarshal(result.Value, &value) != nil {
		return ""
	}
	output := value.Stdout
	if value.Stderr != "" {
		if output != "" && !strings.HasSuffix(output, "\n") {
			output += "\n"
		}
		output += value.Stderr
	}
	return commandOutput(output)
}

// errorText reads a tool error, which is a string or an object with a
// message.
func errorText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var object struct {
		Message string `json:"message"`
		Error   string `json:"error"`
	}
	if json.Unmarshal(raw, &object) == nil {
		if object.Message != "" {
			return object.Message
		}
		return object.Error
	}
	return ""
}

func todoSteps(args toolArgs) []providers.TaskStep {
	steps := make([]providers.TaskStep, 0, len(args.Todos))
	for _, todo := range args.Todos {
		if status, ok := providers.TaskStatus(todo.Status); ok {
			steps = append(steps, providers.TaskStep{Text: todo.Content, Status: status})
		}
	}
	return steps
}

func rawDetail(raw json.RawMessage) string {
	text := strings.TrimSpace(string(raw))
	if text == "" || text == "null" {
		return ""
	}
	return text
}

// commandOutput keeps the end of a command's output, where its result is.
func commandOutput(output string) string {
	output = strings.TrimSpace(ansiEscape.ReplaceAllString(output, ""))
	if len(output) <= maxCommandOutputBytes {
		return output
	}
	start := len(output) - maxCommandOutputBytes
	for start < len(output) && !utf8.RuneStart(output[start]) {
		start++
	}
	return "…" + output[start:]
}

func boundedDetail(detail string) string {
	if len(detail) <= maxDetailBytes {
		return detail
	}
	end := maxDetailBytes
	for end > 0 && !utf8.ValidString(detail[:end]) {
		end--
	}
	return detail[:end] + "…"
}
