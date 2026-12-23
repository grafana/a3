package claude

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"

	"github.com/grafana/a3/internal/providers"
)

var goalStatusPattern = regexp.MustCompile(`^Goal active: ([\s\S]+?) \((?:not yet evaluated|(\d+) turns?)\)`)

// GoalTracker observes native Claude /goal acknowledgements and Stop-hook
// evaluations for one run. The seed is caller knowledge, never a provider event.
// Observe is called sequentially by the conversation's stdout capture.
type GoalTracker struct {
	current          *providers.Goal
	explicit         bool
	modelReply       bool
	background       bool
	acknowledgements map[string]bool
}

func NewGoalTracker(initial *providers.Goal, explicit bool) *GoalTracker {
	return &GoalTracker{current: providers.CloneGoal(initial), explicit: explicit, acknowledgements: make(map[string]bool)}
}

func (t *GoalTracker) Observe(raw string, parsed providers.StreamEvent) providers.StreamEvent {
	var record struct {
		Type            string            `json:"type"`
		Subtype         string            `json:"subtype"`
		Content         string            `json:"content"`
		ParentToolUseID string            `json:"parent_tool_use_id"`
		IsSynthetic     bool              `json:"isSynthetic"`
		IsError         bool              `json:"is_error"`
		TerminalReason  string            `json:"terminal_reason"`
		Result          string            `json:"result"`
		Tasks           []json.RawMessage `json:"tasks"`
		Message         struct {
			Model   string          `json:"model"`
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal([]byte(raw), &record) != nil || record.ParentToolUseID != "" {
		return parsed
	}
	update := func(goal *providers.Goal) {
		t.current = providers.CloneGoal(goal)
		parsed.GoalUpdate = &providers.GoalUpdate{Goal: providers.CloneGoal(goal)}
	}
	switch record.Type {
	case "assistant":
		if record.Message.Model != "<synthetic>" {
			if record.Message.Model != "" && t.current != nil && t.current.Status == "active" {
				t.modelReply = true
			}
			return parsed
		}
		text := strings.TrimSpace(goalText(record.Message.Content))
		suppress := false
		switch {
		case strings.HasPrefix(text, "Goal set: "):
			if objective := strings.TrimSpace(strings.TrimPrefix(text, "Goal set: ")); objective != "" {
				update(&providers.Goal{Objective: objective, Status: "active"})
				t.modelReply = false
				suppress = true
			}
		case strings.HasPrefix(text, "Goal cleared: "):
			update(nil)
			t.modelReply = false
			suppress = true
		case strings.HasPrefix(text, "No goal set"):
			update(nil)
		default:
			if match := goalStatusPattern.FindStringSubmatch(text); match != nil {
				checks := 0
				if match[2] != "" {
					n, err := strconv.Atoi(match[2])
					if err != nil {
						parsed.Err = err
						return parsed
					}
					checks = n
				}
				next := &providers.Goal{Objective: strings.TrimSpace(match[1]), Status: "active", Checks: checks}
				if t.current != nil && t.current.Objective == next.Objective {
					next.LastCheck = t.current.LastCheck
				}
				update(next)
			}
		}
		if suppress {
			// Bound remembered echoes for long interactive sessions.
			if len(t.acknowledgements) >= 16 {
				clear(t.acknowledgements)
			}
			t.acknowledgements[strings.Join(strings.Fields(text), " ")] = true
			parsed.Text = nil
		}
	case "user":
		if !record.IsSynthetic || t.current == nil {
			return parsed
		}
		prefix := "Stop hook feedback:\n[" + t.current.Objective + "]: "
		if feedback, ok := strings.CutPrefix(goalText(record.Message.Content), prefix); ok {
			next := *t.current
			next.Status = "active"
			next.Checks++
			next.LastCheck = strings.TrimSpace(feedback)
			update(&next)
		}
	case "system":
		if record.Subtype == "background_tasks_changed" {
			t.background = len(record.Tasks) > 0
		}
		if record.Subtype == "informational" && strings.HasPrefix(record.Content, "Goal cleared after an unrecoverable error (") && t.current != nil {
			update(nil)
		}
	case "result":
		if t.explicit && (record.Result == "Unknown skill: goal" || record.Result == "Unknown command: goal") {
			parsed.Err = providers.ErrNativeGoalsUnsupported
			return parsed
		}
		if t.acknowledgements[strings.Join(strings.Fields(record.Result), " ")] {
			parsed.Text = nil
		}
		if !record.IsError && t.current != nil && t.current.Status == "active" && t.modelReply && !t.background && (record.TerminalReason == "" || record.TerminalReason == "completed") {
			next := *t.current
			next.Status = "complete"
			update(&next)
		}
	}
	return parsed
}

func goalText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var b strings.Builder
	for _, block := range blocks {
		if block.Type == "text" {
			b.WriteString(block.Text)
		}
	}
	return b.String()
}
