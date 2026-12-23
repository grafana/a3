package acp

import (
	"context"
	"strings"
	"testing"

	acpsdk "github.com/coder/acp-go-sdk"
)

func TestManageTaskActivitiesAndOutput(t *testing.T) {
	t.Parallel()

	var activities []Activity
	runtime := NewRuntime(discardWriteCloser{}, Config{Agent: "antigravity"}, Callbacks{
		Activity: func(event Activity) { activities = append(activities, event) },
	})

	inProgress := acpsdk.ToolCallStatusInProgress
	completed := acpsdk.ToolCallStatusCompleted
	otherKind := acpsdk.ToolKindOther
	rawTitle := "Run manage_task"

	// A backgrounded command registers its task ID so subsequent manage_task rows
	// name both the short ID and the command it started.
	for _, update := range []acpsdk.SessionUpdate{
		{ToolCall: &acpsdk.SessionUpdateToolCall{
			ToolCallId: "cmd-1",
			Kind:       acpsdk.ToolKindExecute,
			Title:      "run_command",
			Status:     inProgress,
			RawInput:   toolJSON(t, map[string]any{"CommandLine": "go test ./internal/harnesschat/..."}),
		}},
		{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
			ToolCallId: "cmd-1",
			Status:     acpsdk.PatchSet(completed),
			RawOutput:  acpsdk.PatchSet(toolJSON(t, "Tool is running as a background task with task id: d65d506c-d1c0-4167-aadb-6d07b92233ec/task-76\nLog output:\nok")),
		}},
	} {
		if err := runtime.SessionUpdate(t.Context(), acpsdk.SessionNotification{Update: update}); err != nil {
			t.Fatalf("SessionUpdate() error = %v", err)
		}
	}

	cases := []struct {
		name      string
		id        string
		title     string
		rawInput  map[string]any
		rawOutput any
		content   []acpsdk.ToolCallContent
		wantTool  string
		wantLabel string
		wantOut   string
	}{
		{
			name:      "list tasks",
			id:        "mt-list",
			title:     "Run manage_task",
			rawInput:  map[string]any{"Action": "list"},
			rawOutput: "No running tasks.",
			wantTool:  "manage_task:list",
			wantLabel: "background tasks",
			wantOut:   "No running tasks.",
		},
		{
			name:      "status pairs with backgrounded command",
			id:        "mt-status",
			title:     "Running manage_task",
			rawInput:  map[string]any{"Action": "status", "TaskId": "d65d506c-d1c0-4167-aadb-6d07b92233ec/task-76"},
			content:   []acpsdk.ToolCallContent{acpsdk.ToolContent(acpsdk.TextBlock("running\nPASS"))},
			wantTool:  "manage_task:status",
			wantLabel: "task-76 · go test ./internal/harnesschat/...",
			wantOut:   "running\nPASS",
		},
		{
			name:      "kill unknown task keeps shortened id",
			id:        "mt-kill",
			title:     "Run manage_task",
			rawInput:  map[string]any{"Action": "kill", "TaskId": "aaaa1111-2222-3333-4444-555566667777/task-9"},
			rawOutput: map[string]any{"output": `Task "aaaa1111-.../task-9" cancelled.`},
			wantTool:  "manage_task:kill",
			wantLabel: "task-9",
			wantOut:   `Task "aaaa1111-.../task-9" cancelled.`,
		},
		{
			name:      "send_input to tracked task",
			id:        "mt-input",
			title:     "Run manage_task",
			rawInput:  map[string]any{"Action": "send_input", "TaskId": "d65d506c-d1c0-4167-aadb-6d07b92233ec/task-76", "Input": "y\n"},
			rawOutput: "Sent input.",
			wantTool:  "manage_task:send_input",
			wantLabel: "task-76 · go test ./internal/harnesschat/...",
			wantOut:   "Sent input.",
		},
	}

	for _, tc := range cases {
		activities = nil
		start := acpsdk.SessionUpdate{ToolCall: &acpsdk.SessionUpdateToolCall{
			ToolCallId: acpsdk.ToolCallId(tc.id),
			Kind:       otherKind,
			Title:      tc.title,
			Status:     inProgress,
			RawInput:   toolJSON(t, tc.rawInput),
		}}
		// Later ToolCallUpdate frames often resend the raw title with nil rawInput.
		finish := acpsdk.SessionUpdate{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
			ToolCallId: acpsdk.ToolCallId(tc.id),
			Kind:       acpsdk.PatchSet(otherKind),
			Title:      acpsdk.PatchSet(rawTitle),
			Status:     acpsdk.PatchSet(completed),
			RawOutput:  acpsdk.PatchSet(toolJSON(t, tc.rawOutput)),
			Content:    acpsdk.PatchSet(tc.content),
		}}
		for _, update := range []acpsdk.SessionUpdate{start, finish} {
			if err := runtime.SessionUpdate(t.Context(), acpsdk.SessionNotification{Update: update}); err != nil {
				t.Fatalf("%s: SessionUpdate() error = %v", tc.name, err)
			}
		}
		if len(activities) != 2 {
			t.Fatalf("%s: got %d activities, want 2", tc.name, len(activities))
		}
		for i, got := range activities {
			if got.Tool != tc.wantTool || got.Label != tc.wantLabel {
				t.Errorf("%s frame %d: got tool=%q label=%q, want tool=%q label=%q", tc.name, i, got.Tool, got.Label, tc.wantTool, tc.wantLabel)
			}
		}
		if activities[1].Detail != tc.wantOut {
			t.Errorf("%s completion detail = %q, want %q", tc.name, activities[1].Detail, tc.wantOut)
		}
	}
}

func TestManageTaskUpgradesWhenRawInputArrivesInUpdate(t *testing.T) {
	t.Parallel()

	var activities []Activity
	runtime := NewRuntime(discardWriteCloser{}, Config{Agent: "antigravity"}, Callbacks{
		Activity: func(event Activity) { activities = append(activities, event) },
	})

	inProgress := acpsdk.ToolCallStatusInProgress
	completed := acpsdk.ToolCallStatusCompleted
	for _, update := range []acpsdk.SessionUpdate{
		{ToolCall: &acpsdk.SessionUpdateToolCall{
			ToolCallId: "mt-stream",
			Kind:       acpsdk.ToolKindOther,
			Title:      "Run manage_task",
			Status:     inProgress,
		}},
		{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
			ToolCallId: "mt-stream",
			RawInput:   acpsdk.PatchSet(toolJSON(t, map[string]any{"Action": "kill", "TaskId": "conv/task-4"})),
			Status:     acpsdk.PatchSet(inProgress),
		}},
		{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
			ToolCallId: "mt-stream",
			Status:     acpsdk.PatchSet(completed),
			RawOutput:  acpsdk.PatchSet(toolJSON(t, "Cancelled.")),
		}},
	} {
		if err := runtime.SessionUpdate(t.Context(), acpsdk.SessionNotification{Update: update}); err != nil {
			t.Fatalf("SessionUpdate() error = %v", err)
		}
	}

	if len(activities) != 3 {
		t.Fatalf("got %d activities, want 3", len(activities))
	}
	if activities[0].Tool != "manage_task" || activities[0].Label != "background tasks" {
		t.Errorf("frame 0 = %+v, want manage_task / background tasks", activities[0])
	}
	if activities[1].Tool != "manage_task:kill" || activities[1].Label != "task-4" {
		t.Errorf("frame 1 = %+v, want manage_task:kill / task-4", activities[1])
	}
	if activities[2].Tool != "manage_task:kill" || activities[2].Label != "task-4" || activities[2].Detail != "Cancelled." {
		t.Errorf("frame 2 = %+v, want manage_task:kill / task-4 / Cancelled.", activities[2])
	}
}

func TestMCPManageTaskIsNotRewritten(t *testing.T) {
	t.Parallel()

	var activities []Activity
	var gotPrompt string
	runtime := NewRuntime(discardWriteCloser{}, Config{Agent: "antigravity"}, Callbacks{
		Activity: func(event Activity) { activities = append(activities, event) },
		Interaction: func(event Interaction) {
			gotPrompt = event.Prompt
			_ = event.Respond(context.Background(), Response{ChoiceIDs: []string{event.Choices[0].ID}})
		},
	})

	completed := acpsdk.ToolCallStatusCompleted
	for _, update := range []acpsdk.SessionUpdate{
		{ToolCall: &acpsdk.SessionUpdateToolCall{
			ToolCallId: "mcp-1",
			Kind:       acpsdk.ToolKindOther,
			Title:      "Run manage_task",
			Status:     acpsdk.ToolCallStatusInProgress,
			RawInput:   toolJSON(t, map[string]any{"Action": "list"}),
			Meta:       acpsdk.Meta{"is_mcp_tool_call": toolJSON(t, true)},
		}},
		// Later ToolCallUpdate frames often omit _meta while reusing the remembered title.
		{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
			ToolCallId: "mcp-1",
			Status:     acpsdk.PatchSet(completed),
			RawOutput:  acpsdk.PatchSet(toolJSON(t, "mcp result")),
		}},
	} {
		if err := runtime.SessionUpdate(t.Context(), acpsdk.SessionNotification{Update: update}); err != nil {
			t.Fatalf("SessionUpdate() error = %v", err)
		}
	}
	if len(activities) != 2 {
		t.Fatalf("got %d activities, want 2", len(activities))
	}
	for i, got := range activities {
		if got.Tool != "other" || got.Label != "Run manage_task" {
			t.Fatalf("frame %d MCP tool call was rewritten: %+v", i, got)
		}
	}
	if activities[1].Detail != "mcp result" {
		t.Fatalf("completion detail = %q, want %q", activities[1].Detail, "mcp result")
	}

	title := "Run manage_task?"
	kind := acpsdk.ToolKindOther
	_, err := runtime.RequestPermission(t.Context(), acpsdk.RequestPermissionRequest{
		ToolCall: acpsdk.ToolCallUpdate{
			ToolCallId: "mcp-1",
			Kind:       acpsdk.PatchSet(kind),
			Title:      acpsdk.PatchSet(title),
			RawInput:   acpsdk.PatchSet(toolJSON(t, map[string]any{"Action": "kill", "TaskId": "sess/task-1"})),
		},
		Options: []acpsdk.PermissionOption{{
			OptionId: "allow",
			Name:     "Allow",
			Kind:     acpsdk.PermissionOptionKindAllowOnce,
		}},
	})
	if err != nil {
		t.Fatalf("RequestPermission() error = %v", err)
	}
	if gotPrompt != "Run manage_task?" {
		t.Fatalf("MCP permission prompt = %q, want %q", gotPrompt, "Run manage_task?")
	}
}

func TestManageTaskPermissionPromptIsReadable(t *testing.T) {
	t.Parallel()

	var gotPrompt string
	runtime := NewRuntime(discardWriteCloser{}, Config{Agent: "antigravity"}, Callbacks{
		Interaction: func(event Interaction) {
			gotPrompt = event.Prompt
			_ = event.Respond(context.Background(), Response{ChoiceIDs: []string{event.Choices[0].ID}})
		},
	})

	title := "Run manage_task?"
	kind := acpsdk.ToolKindOther
	_, err := runtime.RequestPermission(t.Context(), acpsdk.RequestPermissionRequest{
		ToolCall: acpsdk.ToolCallUpdate{
			ToolCallId: "perm-1",
			Kind:       acpsdk.PatchSet(kind),
			Title:      acpsdk.PatchSet(title),
			RawInput:   acpsdk.PatchSet(toolJSON(t, map[string]any{"Action": "kill", "TaskId": "sess/task-12"})),
		},
		Options: []acpsdk.PermissionOption{{
			OptionId: "allow",
			Name:     "Allow",
			Kind:     acpsdk.PermissionOptionKindAllowOnce,
		}},
	})
	if err != nil {
		t.Fatalf("RequestPermission() error = %v", err)
	}
	if gotPrompt != "Stop task task-12" {
		t.Fatalf("permission prompt = %q, want %q", gotPrompt, "Stop task task-12")
	}
}

func TestLongBackgroundCommandSummaryIsBounded(t *testing.T) {
	t.Parallel()

	var activities []Activity
	runtime := NewRuntime(discardWriteCloser{}, Config{Agent: "antigravity"}, Callbacks{
		Activity: func(event Activity) { activities = append(activities, event) },
	})

	longCmd := "go test -v -race ./internal/harnesschat/very/long/package/path/that/exceeds/fifty/characters"
	for _, update := range []acpsdk.SessionUpdate{
		{ToolCall: &acpsdk.SessionUpdateToolCall{
			ToolCallId: "cmd-long",
			Kind:       acpsdk.ToolKindExecute,
			Title:      longCmd,
			Status:     acpsdk.ToolCallStatusCompleted,
			RawOutput:  toolJSON(t, "Tool is running as a background task with task id: sess/task-3"),
		}},
		{ToolCall: &acpsdk.SessionUpdateToolCall{
			ToolCallId: "mt-long",
			Kind:       acpsdk.ToolKindOther,
			Title:      "Run manage_task",
			Status:     acpsdk.ToolCallStatusInProgress,
			RawInput:   toolJSON(t, map[string]any{"Action": "status", "TaskId": "sess/task-3"}),
		}},
	} {
		if err := runtime.SessionUpdate(t.Context(), acpsdk.SessionNotification{Update: update}); err != nil {
			t.Fatalf("SessionUpdate() error = %v", err)
		}
	}

	got := activities[len(activities)-1].Label
	if !strings.HasPrefix(got, "task-3 · go test ") || !strings.HasSuffix(got, "…") {
		t.Fatalf("label = %q, want bounded summary with task-3 prefix and ellipsis", got)
	}
}
