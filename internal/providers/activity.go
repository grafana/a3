package providers

import (
	"encoding/json"
	"strings"
	"unicode/utf8"
)

const maxActivityDetailBytes = 2048

// NativeToolActivity contains the native evidence needed to normalize one
// provider tool lifecycle update.
type NativeToolActivity struct {
	ID        string
	Name      string
	Status    string
	Input     map[string]any
	SkillTool string
}

// NormalizeToolActivity converts one native tool call into shared activity
// fields. SkillTool is matched exactly; an empty value disables skill
// classification for the adapter.
func NormalizeToolActivity(native NativeToolActivity) Activity {
	kind := classifyToolActivity(native.Name)
	label := firstActivityString(native.Input, "command", "file_path", "path", "query", "url", "prompt")
	if native.SkillTool != "" && native.Name == native.SkillTool {
		kind = "skill"
		label = firstActivityString(native.Input, "skill", "skill_name", "skillName", "name")
	}
	if label == "" {
		label = native.Name
	}
	detail := ""
	if len(native.Input) > 0 {
		detail = BoundedActivityDetail(native.Input)
	}
	return Activity{
		ID:     native.ID,
		Kind:   kind,
		Status: native.Status,
		Label:  label,
		Detail: detail,
	}
}

func classifyToolActivity(name string) string {
	name = strings.ToLower(name)
	switch {
	case activityContainsAny(name, "bash", "shell", "command", "exec"):
		return "command"
	case activityContainsAny(name, "edit", "write", "patch", "file_change"):
		return "file-change"
	case activityContainsAny(name, "websearch", "web_search", "webfetch", "web_fetch"):
		return "web-search"
	case activityContainsAny(name, "task", "agent", "delegate"):
		return "delegated-agent"
	case strings.Contains(name, "image"):
		return "image"
	default:
		return "tool"
	}
}

func activityContainsAny(value string, candidates ...string) bool {
	for _, candidate := range candidates {
		if strings.Contains(value, candidate) {
			return true
		}
	}
	return false
}

func firstActivityString(values map[string]any, keys ...string) string {
	for _, key := range keys {
		if value, ok := values[key].(string); ok && value != "" {
			return value
		}
	}
	return ""
}

// BoundedActivityDetail preserves the existing compact human-readable detail
// convention while limiting UTF-8 output size.
func BoundedActivityDetail(value any) string {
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
