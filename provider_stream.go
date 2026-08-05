package a3

import (
	"github.com/grafana/a3/providers"
	"github.com/grafana/a3/providers/claude"
	"github.com/grafana/a3/providers/codex"
	"github.com/grafana/a3/providers/cursor"
	"github.com/grafana/a3/providers/gemini"
	"github.com/grafana/a3/providers/opencode"
	"github.com/grafana/a3/providers/pi"
	"github.com/grafana/a3/providers/qwen"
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
	default:
		return providers.StreamEvent{}
	}
}
