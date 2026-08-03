package a3

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

const maxActivityDetailBytes = 2048

type activityFragment struct {
	id     string
	kind   ActivityKind
	status ActivityStatus
	label  string
	detail string
}

type providerEnvelope struct {
	Type       string          `json:"type"`
	Subtype    string          `json:"subtype"`
	SessionID  string          `json:"session_id"`
	Session    string          `json:"sessionId"`
	SessionUC  string          `json:"sessionID"`
	ToolID     string          `json:"tool_id"`
	ToolName   string          `json:"tool_name"`
	Status     string          `json:"status"`
	IsError    bool            `json:"is_error"`
	Result     string          `json:"result"`
	Error      json.RawMessage `json:"error"`
	ToolCallID string          `json:"toolCallId"`
	PiToolName string          `json:"toolName"`
	Args       map[string]any  `json:"args"`
	Parameters map[string]any  `json:"parameters"`
	CallID     string          `json:"call_id"`
	ToolCall   map[string]struct {
		Args   map[string]any `json:"args"`
		Result map[string]any `json:"result"`
	} `json:"tool_call"`
	Event struct {
		Type         string    `json:"type"`
		ContentBlock toolBlock `json:"content_block"`
	} `json:"event"`
	Message struct {
		Content []toolBlock `json:"content"`
	} `json:"message"`
	Part struct {
		ID     string `json:"id"`
		CallID string `json:"callID"`
		Type   string `json:"type"`
		Tool   string `json:"tool"`
		State  struct {
			Status string         `json:"status"`
			Input  map[string]any `json:"input"`
			Output string         `json:"output"`
			Error  string         `json:"error"`
		} `json:"state"`
	} `json:"part"`
}

func providerTerminalError(provider Provider, data string) error {
	var envelope providerEnvelope
	if json.Unmarshal([]byte(data), &envelope) != nil || envelope.Type != "result" {
		return nil
	}
	failed := false
	switch provider {
	case ProviderClaude, ProviderQwen, ProviderCursor:
		failed = envelope.IsError
	case ProviderGemini:
		failed = strings.EqualFold(envelope.Status, "error")
	}
	if !failed {
		return nil
	}
	detail := firstNonEmpty(providerErrorDetail(envelope.Error), envelope.Result, envelope.Subtype)
	if detail == "" {
		return fmt.Errorf("%s result failed", provider)
	}
	return fmt.Errorf("%s result failed: %s", provider, detail)
}

func providerErrorDetail(raw json.RawMessage) string {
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

type toolBlock struct {
	Type      string         `json:"type"`
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	Input     map[string]any `json:"input"`
	ToolUseID string         `json:"tool_use_id"`
	IsError   bool           `json:"is_error"`
	Content   any            `json:"content"`
}

func parseProviderActivities(provider Provider, data string) []activityFragment {
	var envelope providerEnvelope
	if json.Unmarshal([]byte(data), &envelope) != nil {
		return nil
	}
	prefix := string(provider) + ":"
	var activities []activityFragment
	switch provider {
	case ProviderClaude, ProviderQwen:
		if envelope.Type == "stream_event" && envelope.Event.Type == "content_block_start" && envelope.Event.ContentBlock.Type == "tool_use" {
			block := envelope.Event.ContentBlock
			activities = append(activities, toolActivity(prefix+block.ID, block.Name, block.Input, ActivityStatusRunning))
		}
		for _, block := range envelope.Message.Content {
			switch block.Type {
			case "tool_use":
				activities = append(activities, toolActivity(prefix+block.ID, block.Name, block.Input, ActivityStatusRunning))
			case "tool_result":
				status := ActivityStatusCompleted
				if block.IsError {
					status = ActivityStatusFailed
				}
				activities = append(activities, activityFragment{id: prefix + block.ToolUseID, status: status, detail: boundedDetail(block.Content)})
			}
		}
	case ProviderGemini:
		switch envelope.Type {
		case "tool_use":
			activities = append(activities, toolActivity(prefix+envelope.ToolID, envelope.ToolName, envelope.Parameters, ActivityStatusRunning))
		case "tool_result":
			status := ActivityStatusCompleted
			if envelope.Status == "error" {
				status = ActivityStatusFailed
			}
			activities = append(activities, activityFragment{id: prefix + envelope.ToolID, status: status})
		}
	case ProviderCursor:
		if envelope.Type != "tool_call" {
			break
		}
		for name, call := range envelope.ToolCall {
			status := ActivityStatusRunning
			if envelope.Subtype == "completed" {
				status = ActivityStatusCompleted
				if _, failed := call.Result["error"]; failed {
					status = ActivityStatusFailed
				}
			}
			activities = append(activities, toolActivity(prefix+envelope.CallID, name, call.Args, status))
			break
		}
	case ProviderOpencode:
		if envelope.Type == "tool_use" || envelope.Part.Type == "tool" {
			id := envelope.Part.ID
			if id == "" {
				id = envelope.Part.CallID
			}
			terminal := normalizeProviderStatus(envelope.Part.State.Status)
			activity := toolActivity(prefix+id, envelope.Part.Tool, envelope.Part.State.Input, ActivityStatusRunning)
			activities = append(activities, activity)
			activity.status = terminal
			activity.detail = boundedDetail(firstNonEmpty(envelope.Part.State.Error, envelope.Part.State.Output))
			activities = append(activities, activity)
		}
	case ProviderPi:
		switch envelope.Type {
		case "tool_execution_start":
			activities = append(activities, toolActivity(prefix+envelope.ToolCallID, envelope.PiToolName, envelope.Args, ActivityStatusRunning))
		case "tool_execution_end":
			status := ActivityStatusCompleted
			if envelope.IsError {
				status = ActivityStatusFailed
			}
			activities = append(activities, toolActivity(prefix+envelope.ToolCallID, envelope.PiToolName, nil, status))
		}
	}
	return activities
}

func toolActivity(id, name string, input map[string]any, status ActivityStatus) activityFragment {
	kind := classifyTool(name)
	label := firstString(input, "command", "file_path", "path", "query", "url", "prompt")
	if label == "" {
		label = name
	}
	detail := ""
	if len(input) > 0 {
		detail = boundedDetail(input)
	}
	return activityFragment{id: id, kind: kind, status: status, label: label, detail: detail}
}

func classifyTool(name string) ActivityKind {
	name = strings.ToLower(name)
	switch {
	case containsAny(name, "bash", "shell", "command", "exec"):
		return ActivityKindCommand
	case containsAny(name, "edit", "write", "patch", "file_change"):
		return ActivityKindFileChange
	case containsAny(name, "websearch", "web_search", "webfetch", "web_fetch"):
		return ActivityKindWebSearch
	case containsAny(name, "task", "agent", "delegate"):
		return ActivityKindDelegatedAgent
	case containsAny(name, "image"):
		return ActivityKindImage
	default:
		return ActivityKindTool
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

func normalizeProviderStatus(status string) ActivityStatus {
	switch strings.ToLower(status) {
	case "error", "failed":
		return ActivityStatusFailed
	case "cancelled", "canceled", "stopped", "aborted":
		return ActivityStatusStopped
	default:
		return ActivityStatusCompleted
	}
}

func conversationFromProviderEvent(data string) string {
	var envelope providerEnvelope
	if json.Unmarshal([]byte(data), &envelope) != nil {
		return ""
	}
	return firstNonEmpty(envelope.SessionID, envelope.Session, envelope.SessionUC)
}

func (r *Process) updateProviderConversation(provider Provider, sessionID string) error {
	if provider == "" || sessionID == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	conversation, err := r.result.Conversation.WithProvider(provider, sessionID)
	if err != nil {
		return fmt.Errorf("capture %s conversation: %w", provider, err)
	}
	r.result.Conversation = conversation
	return nil
}

func firstString(values map[string]any, keys ...string) string {
	for _, key := range keys {
		if value, ok := values[key].(string); ok && value != "" {
			return value
		}
	}
	return ""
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
	if len(detail) > maxActivityDetailBytes {
		end := maxActivityDetailBytes
		for end > 0 && !utf8.ValidString(detail[:end]) {
			end--
		}
		return detail[:end] + "…"
	}
	return detail
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
