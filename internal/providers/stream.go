package providers

import (
	"encoding/json"
	"strings"
	"time"
)

// StreamEvent is one provider package's interpretation of a native JSON line.
// The root package projects these strings into its public event types.
type StreamEvent struct {
	// Recognized reports whether the line belongs to the provider's structured protocol.
	Recognized bool
	// GoalUpdate is a native goal change. A nil Goal means cleared.
	GoalUpdate *GoalUpdate
	// Continuation is a provider-native session or thread ID revealed by the line.
	Continuation string
	// Text contains assistant text updates revealed by the line.
	Text []TextFragment
	// Activities contains tool activity updates revealed by the line.
	Activities []Activity
	// Reasoning contains thinking updates revealed by the line.
	Reasoning []ReasoningFragment
	// Threads contains child-thread lifecycle updates revealed by the line,
	// such as a subagent that started or ended.
	Threads []Thread
	// Err is a terminal provider error reported by an otherwise successful process.
	Err error
}

// Thread is one child-thread lifecycle update, such as a subagent.
type Thread struct {
	// ID identifies the thread within the conversation.
	ID string
	// ParentID is the parent thread; empty for the root conversation.
	ParentID string
	// Status is the provider-neutral thread status.
	Status string
	// Title names the thread for the user.
	Title string
	// Prompt is the task the parent gave the thread.
	Prompt string
	// Progress is what a running thread does now, such as its latest step.
	Progress string
	// KnownOnly marks an update from a record that may not be about a
	// thread, such as a task that may be a shell command. The conversation
	// applies it only to a thread it already reported.
	KnownOnly bool
}

// ReasoningFragment is one native thinking update.
type ReasoningFragment struct {
	// ID identifies one thinking block.
	ID string
	// ThreadID is the child thread that thought; empty for the root.
	ThreadID string
	// Delta is newly streamed thinking text.
	Delta string
}

// TextFragment is one native assistant text update.
type TextFragment struct {
	// ID identifies one logical assistant message.
	ID string
	// ThreadID is the child thread that wrote the text; empty for the root.
	ThreadID string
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
	// Tool is the provider-native tool name, when the activity is a tool call.
	Tool string
	// ThreadID is the child thread that did the work; empty for the root.
	ThreadID string
	// Diff is the unified diff of a file change, when the provider tells
	// it; see diff.go.
	Diff string
	// MCP is the MCP tool call of the activity, as far as the line tells
	// it; see MCPCall.
	MCP *MCPCall
	// Background marks work that runs on after the call that started it,
	// such as a background shell command, until the provider reports its
	// end.
	Background bool
	// StartedBy is the ID of the activity that started background work. The
	// conversation gives the work that call's label, such as its command, as
	// its detail.
	StartedBy string
	// KnownOnly marks an update from a record that may not be about an
	// activity, such as a task that may be a subagent. The conversation
	// applies it only to a running activity it already reported.
	KnownOnly bool
}

// MCPCall is an MCP tool call, for an MCP Apps host: a running call names its
// server, tool and arguments, and a finished one carries its result. Claude
// Code tells the result on a line of its own, with only the call's ID.
type MCPCall struct {
	Server    string          `json:"server"`
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
	// Result is the call's MCP result, when the provider tells it and it is
	// not larger than MaxMCPResultBytes.
	Result json.RawMessage `json:"result"`
	// ResourceURI is the ui:// resource of the tool's view, when the
	// provider names it with the call.
	ResourceURI string `json:"resourceUri"`
	// Title and ServerTitle name the tool and its server as the provider
	// shows them, and IconURL is the https URL of the server's icon, when
	// the provider tells them, as Claude Code does for a claude.ai connector.
	Title       string `json:"title"`
	ServerTitle string `json:"serverTitle"`
	IconURL     string `json:"iconUrl"`
}

// MCPTitle is a tool or server name a provider shows for an MCP call, with
// its spaces collapsed, or empty for a name longer than 160 bytes.
func MCPTitle(value string) string {
	value = strings.Join(strings.Fields(value), " ")
	if len(value) > 160 {
		return ""
	}
	return value
}

// MaxMCPResultBytes bounds the result an MCP call carries.
const MaxMCPResultBytes = 256 << 10

// ContextUsage is how full the model's context window is. See the root
// package's ContextUsageEvent.
type ContextUsage struct {
	ThreadID   string
	Used       int
	Input      int
	Limit      int
	Categories []ContextCategory
	// PromptCacheTTL is how long the provider keeps the prompt cache that
	// the turn's last request wrote, when it reports it. Zero when unknown.
	PromptCacheTTL time.Duration
}

// ContextCategory is one provider-reported part of a context window.
type ContextCategory struct {
	ID     string
	Tokens int
}
