package a3

import (
	"github.com/grafana/a3/internal/providers"
	"github.com/grafana/a3/internal/providers/claude"
	"github.com/grafana/a3/internal/providers/codex"
	"github.com/grafana/a3/internal/providers/cursor"
	"github.com/grafana/a3/internal/providers/gemini"
	"github.com/grafana/a3/internal/providers/grafanaassistant"
	"github.com/grafana/a3/internal/providers/opencode"
	"github.com/grafana/a3/internal/providers/pi"
	"github.com/grafana/a3/internal/providers/qwen"
	"github.com/grafana/a3/internal/providers/testecho"
)

func parseProviderStreamEvent(provider Provider, data string) providers.StreamEvent {
	switch provider {
	case Claude:
		return claude.Parse(data)
	case Codex:
		return codex.Parse(data)
	case Gemini:
		return gemini.Parse(data)
	case Cursor:
		return cursor.Parse(data)
	case Qwen:
		return qwen.Parse(data)
	case Opencode:
		return opencode.Parse(data)
	case Pi:
		return pi.Parse(data)
	case GrafanaAssistant:
		return grafanaassistant.Parse(data)
	case TestEcho:
		return testecho.Parse(data)
	default:
		return providers.StreamEvent{}
	}
}

// claudeTaskList follows Claude Code's task list for a Claude conversation.
func claudeTaskList(req Request) *claude.TaskList {
	if req.Provider != Claude {
		return nil
	}
	return claude.NewTaskList(req.Env)
}
