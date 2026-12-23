package a3

import (
	"log/slog"
	"slices"
)

// operationRequest removes content and actions that require a conversation
// turn. It deliberately retains launch settings, provider configuration,
// permission policy, MCP servers and workspace roots: their existing validation
// still applies, including provider mismatches and malformed security settings.
// Lifecycle metadata, event retention and output callbacks also remain intact.
func (c *Client) operationRequest(operation string, req Request) Request {
	var fields []string
	ignoreString := func(name string, value *string) {
		if *value != "" {
			fields = append(fields, name)
			*value = ""
		}
	}
	ignoreBool := func(name string, value *bool) {
		if *value {
			fields = append(fields, name)
			*value = false
		}
	}
	if req.Goal != nil {
		fields = append(fields, "Goal")
		req.Goal = nil
	}
	if req.InitialGoal != nil {
		fields = append(fields, "InitialGoal")
		req.InitialGoal = nil
	}
	ignoreString("Prompt", &req.Prompt)
	ignoreString("Claude.SkillCommand", &req.Claude.SkillCommand)
	if req.Continuation != "" {
		fields = append(fields, "Continuation")
		req.Continuation = ""
	}
	if len(req.Images) > 0 {
		fields = append(fields, "Images")
		req.Images = nil
	}
	if len(req.Attachments) > 0 {
		fields = append(fields, "Attachments")
		req.Attachments = nil
	}
	ignoreBool("GroupQuestions", &req.GroupQuestions)
	ignoreBool("FollowSubagents", &req.FollowSubagents)
	ignoreString("OpenCode.RewindAfterMessage", &req.OpenCode.RewindAfterMessage)
	ignoreBool("CursorSDK.Summarize", &req.CursorSDK.Summarize)
	ignoreBool("Codex.ForkOnBusy", &req.Codex.ForkOnBusy)
	ignoreBool("Codex.Compact", &req.Codex.Compact)
	ignoreString("Codex.CollaborationMode", &req.Codex.CollaborationMode)
	ignoreString("Codex.RevertBeforeTurn", &req.Codex.RevertBeforeTurn)
	ignoreBool("Pi.Compact", &req.Pi.Compact)
	ignoreString("Pi.CompactInstructions", &req.Pi.CompactInstructions)
	ignoreString("Pi.ForkBefore", &req.Pi.ForkBefore)
	ignoreString("Pi.NavigateTo", &req.Pi.NavigateTo)
	ignoreString("Pi.NavigateCommand", &req.Pi.NavigateCommand)
	ignoreString("Pi.SetModel", &req.Pi.SetModel)
	ignoreString("Pi.ThinkingLevel", &req.Pi.ThinkingLevel)
	ignoreBool("Pi.ReadTurnEntries", &req.Pi.ReadTurnEntries)
	// Only ACP discovery opens a session and applies these choices. SDK
	// discovery lists account models; authentication never opens a session.
	if operation != "DescribeSession" || req.Provider == CursorSDK {
		ignoreString("Model", &req.Model)
		ignoreString("SessionMode", &req.SessionMode)
		ignoreString("ThoughtLevel", &req.ThoughtLevel)
	}
	if len(fields) == 0 {
		return req
	}
	slices.Sort(fields)
	if c.warningHandler != nil {
		c.warningHandler(operation, fields)
		return req
	}
	slog.Warn("a3: ignoring request fields", "operation", operation, "fields", fields)
	return req
}
