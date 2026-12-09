package providers

import "strings"

// StreamEvent is one provider package's interpretation of a native JSON line.
// The root package projects these strings into its public event types.
type StreamEvent struct {
	// Recognized reports whether the line belongs to the provider's structured protocol.
	Recognized bool
	// Continuation is a provider-native session or thread ID revealed by the line.
	Continuation string
	// Text contains assistant text updates revealed by the line.
	Text []TextFragment
	// Activities contains tool activity updates revealed by the line.
	Activities []Activity
	// Err is a terminal provider error reported by an otherwise successful process.
	Err error
}

// TextFragment is one native assistant text update.
type TextFragment struct {
	// ID identifies one logical assistant message.
	ID string
	// Delta is newly streamed text.
	Delta string
	// Text is the complete message text when Complete is true.
	Text string
	// Complete reports that Text completes the message.
	Complete bool
	// Summary reports that Text repeats a provider terminal summary.
	Summary bool
}

// Activity is one provider-normalized tool activity update.
type Activity struct {
	MCP *MCPCall
	// ID is the provider-prefixed native activity identifier.
	ID string
	// Kind is the provider-neutral activity kind.
	Kind string
	// Status is the provider-neutral activity status.
	Status string
	// Label is a compact activity description.
	Label string
	// Detail is bounded provider detail.
	Detail string
}

// MCPCall identifies a tool and its server. Titles and IconURL are optional provider display metadata.
type MCPCall struct {
	Server, Tool                string
	Title, ServerTitle, IconURL string
}

// MCPTitle normalizes a provider display name and discards oversized values.
func MCPTitle(value string) string {
	value = strings.Join(strings.Fields(value), " ")
	if len(value) > 160 {
		return ""
	}
	return value
}
