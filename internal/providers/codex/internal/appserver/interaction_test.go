package codexapp

import (
	"bytes"
	"context"
	"reflect"
	"testing"
)

func TestRuntimePublishesApprovalInteractions(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		line       string
		wantID     string
		wantTitle  string
		wantPrompt string
		response   Response
		wantResult map[string]any
	}{
		{
			name:       "command",
			line:       "{\"id\":\"rpc-1\",\"method\":\"item/commandExecution/requestApproval\",\"params\":{\"threadId\":\"thread-1\",\"turnId\":\"turn-1\",\"itemId\":\"cmd-1\",\"command\":\"go test ./...\",\"cwd\":\"/workspace\",\"reason\":\"Needs network access\",\"availableDecisions\":[\"accept\",\"acceptForSession\",\"decline\",\"cancel\"],\"startedAtMs\":1}}",
			wantID:     "cmd-1",
			wantTitle:  "Approve command",
			wantPrompt: "Needs network access",
			response:   Response{ChoiceIDs: []string{"acceptForSession"}},
			wantResult: map[string]any{"decision": "acceptForSession"},
		},
		{
			name:       "file change",
			line:       "{\"id\":\"rpc-1\",\"method\":\"item/fileChange/requestApproval\",\"params\":{\"threadId\":\"thread-1\",\"turnId\":\"turn-1\",\"itemId\":\"patch-1\",\"reason\":\"Write generated files\",\"grantRoot\":\"/workspace\",\"startedAtMs\":1}}",
			wantID:     "patch-1",
			wantTitle:  "Approve file changes",
			wantPrompt: "Write generated files",
			response:   Response{ChoiceIDs: []string{"decline"}},
			wantResult: map[string]any{"decision": "decline"},
		},
		{
			name:       "permissions",
			line:       "{\"id\":\"rpc-1\",\"method\":\"item/permissions/requestApproval\",\"params\":{\"threadId\":\"thread-1\",\"turnId\":\"turn-1\",\"itemId\":\"permissions-1\",\"cwd\":\"/workspace\",\"reason\":\"Access shared source\",\"permissions\":{\"network\":{\"enabled\":true},\"fileSystem\":{\"write\":[\"/workspace/shared\"]}},\"startedAtMs\":1}}",
			wantID:     "permissions-1",
			wantTitle:  "Grant permissions",
			wantPrompt: "Access shared source",
			response:   Response{ChoiceIDs: []string{"acceptForSession"}},
			wantResult: map[string]any{
				"permissions": map[string]any{
					"network":    map[string]any{"enabled": true},
					"fileSystem": map[string]any{"write": []any{"/workspace/shared"}},
				},
				"scope": "session",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var stdin bytes.Buffer
			var interactions []Interaction
			runtime := New(&stdin, Config{}, Callbacks{Interaction: func(interaction Interaction) {
				interactions = append(interactions, interaction)
			}})
			runtime.threadID = "thread-1"

			runtime.HandleLine(tt.line)

			if len(interactions) != 1 {
				t.Fatalf("interactions = %#v, want one", interactions)
			}
			interaction := interactions[0]
			if interaction.ID != tt.wantID || interaction.ThreadID != "" || interaction.Kind != "permission" {
				t.Fatalf("interaction identity = %#v", interaction)
			}
			if interaction.Title != tt.wantTitle || interaction.Prompt != tt.wantPrompt {
				t.Fatalf("interaction copy = %#v", interaction)
			}
			if got := choiceIDs(interaction.Choices); !reflect.DeepEqual(got, []string{"accept", "acceptForSession", "decline", "cancel"}) {
				t.Fatalf("choice IDs = %#v", got)
			}
			if stdin.Len() != 0 {
				t.Fatalf("stdin before response = %q", stdin.String())
			}
			if err := interaction.Respond(context.Background(), tt.response); err != nil {
				t.Fatal(err)
			}

			want := map[string]any{"id": "rpc-1", "result": tt.wantResult}
			if got := rpcLines(t, stdin.String()); len(got) != 1 || !reflect.DeepEqual(got[0], want) {
				t.Fatalf("response = %#v, want %#v", got, want)
			}
		})
	}
}

func TestRuntimeAggregatesRequestUserInputQuestions(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	var interactions []Interaction
	runtime := New(&stdin, Config{}, Callbacks{Interaction: func(interaction Interaction) {
		interactions = append(interactions, interaction)
	}})
	runtime.threadID = "thread-1"
	runtime.HandleLine("{\"id\":9,\"method\":\"item/tool/requestUserInput\",\"params\":{\"threadId\":\"thread-1\",\"turnId\":\"turn-1\",\"itemId\":\"input-1\",\"questions\":[{\"id\":\"language\",\"header\":\"Language\",\"question\":\"Which language?\",\"isOther\":true,\"options\":[{\"label\":\"Go\",\"description\":\"Use Go\"},{\"label\":\"Rust\",\"description\":\"Use Rust\"}]},{\"id\":\"token\",\"header\":\"Token\",\"question\":\"Paste the token\",\"isOther\":true,\"isSecret\":true}]}}")

	if len(interactions) != 2 {
		t.Fatalf("interactions = %#v, want two", interactions)
	}
	first := interactions[0]
	if first.ID != "input-1:language" || first.ThreadID != "" || first.Kind != "selection" || first.Title != "Language" || first.Prompt != "Which language?" || !first.AllowText || first.Multiple || first.Secret {
		t.Fatalf("first interaction = %#v", first)
	}
	wantChoices := []Choice{{ID: "Go", Label: "Go", Description: "Use Go"}, {ID: "Rust", Label: "Rust", Description: "Use Rust"}}
	if !reflect.DeepEqual(first.Choices, wantChoices) {
		t.Fatalf("first choices = %#v, want %#v", first.Choices, wantChoices)
	}
	second := interactions[1]
	if second.ID != "input-1:token" || second.Kind != "text" || second.Title != "Token" || second.Prompt != "Paste the token" || !second.AllowText || !second.Secret {
		t.Fatalf("second interaction = %#v", second)
	}

	if err := second.Respond(context.Background(), Response{Text: "s3cr3t"}); err != nil {
		t.Fatal(err)
	}
	if stdin.Len() != 0 {
		t.Fatalf("stdin before all answers = %q", stdin.String())
	}
	if err := first.Respond(context.Background(), Response{ChoiceIDs: []string{"Go"}}); err != nil {
		t.Fatal(err)
	}

	lines := rpcLines(t, stdin.String())
	if len(lines) != 1 || lines[0]["id"] != float64(9) {
		t.Fatalf("response = %#v", lines)
	}
	wantResult := map[string]any{"answers": map[string]any{
		"language": map[string]any{"answers": []any{"Go"}},
		"token":    map[string]any{"answers": []any{"s3cr3t"}},
	}}
	if !reflect.DeepEqual(lines[0]["result"], wantResult) {
		t.Fatalf("result = %#v, want %#v", lines[0]["result"], wantResult)
	}
}

func TestRuntimeCancelsRequestUserInputSafely(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	var interaction Interaction
	runtime := New(&stdin, Config{}, Callbacks{Interaction: func(event Interaction) { interaction = event }})
	runtime.HandleLine("{\"id\":\"input-rpc\",\"method\":\"item/tool/requestUserInput\",\"params\":{\"threadId\":\"thread-1\",\"turnId\":\"turn-1\",\"itemId\":\"input-1\",\"questions\":[{\"id\":\"answer\",\"header\":\"Answer\",\"question\":\"Continue?\",\"options\":[{\"label\":\"Yes\",\"description\":\"Continue\"}]}]}}")

	if err := interaction.Respond(context.Background(), Response{Cancel: true}); err != nil {
		t.Fatal(err)
	}
	lines := rpcLines(t, stdin.String())
	want := map[string]any{
		"id": "input-rpc",
		"error": map[string]any{
			"code":    float64(-32000),
			"message": "interaction cancelled",
		},
	}
	if len(lines) != 1 || !reflect.DeepEqual(lines[0], want) {
		t.Fatalf("response = %#v, want %#v", lines, want)
	}
}

func TestRuntimeCanCancelCommandWhenCancelIsNotAdvertised(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	var interaction Interaction
	runtime := New(&stdin, Config{}, Callbacks{Interaction: func(event Interaction) { interaction = event }})
	runtime.HandleLine("{\"id\":\"rpc-1\",\"method\":\"item/commandExecution/requestApproval\",\"params\":{\"threadId\":\"thread-1\",\"itemId\":\"cmd-1\",\"command\":\"go test ./...\",\"availableDecisions\":[\"accept\",\"decline\"]}}")

	if err := interaction.Respond(context.Background(), Response{Cancel: true}); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"id": "rpc-1", "result": map[string]any{"decision": "cancel"}}
	if got := rpcLines(t, stdin.String()); len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Fatalf("response = %#v, want %#v", got, want)
	}
}

func TestRuntimeRejectsInvalidInteractionResponse(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	var interaction Interaction
	runtime := New(&stdin, Config{}, Callbacks{Interaction: func(event Interaction) { interaction = event }})
	runtime.HandleLine("{\"id\":10,\"method\":\"item/fileChange/requestApproval\",\"params\":{\"threadId\":\"thread-1\",\"turnId\":\"turn-1\",\"itemId\":\"patch-1\",\"startedAtMs\":1}}")

	if err := interaction.Respond(context.Background(), Response{ChoiceIDs: []string{"maybe"}}); err == nil {
		t.Fatal("invalid response succeeded")
	}
	if stdin.Len() != 0 {
		t.Fatalf("stdin = %q, want no provider response", stdin.String())
	}
}

func choiceIDs(choices []Choice) []string {
	ids := make([]string, len(choices))
	for i, choice := range choices {
		ids[i] = choice.ID
	}
	return ids
}
