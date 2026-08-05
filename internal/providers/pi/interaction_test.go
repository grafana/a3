package pi

import (
	"context"
	"reflect"
	"testing"
)

func TestRuntimePublishesSelectInteraction(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	var interaction Interaction
	runtime := NewRuntime(stdin, RuntimeCallbacks{Interaction: func(event Interaction) { interaction = event }})
	runtime.HandleLine("{\"type\":\"extension_ui_request\",\"id\":\"dialog-1\",\"method\":\"select\",\"title\":\"Choose mode\",\"options\":[\"Fast\",\"Safe\"],\"timeout\":5000}")

	if interaction.ID != "dialog-1" || interaction.Kind != "selection" || interaction.Title != "Select" || interaction.Prompt != "Choose mode" || interaction.AllowText || interaction.Multiple || interaction.Secret {
		t.Fatalf("interaction = %#v", interaction)
	}
	wantChoices := []Choice{{ID: "Fast", Label: "Fast"}, {ID: "Safe", Label: "Safe"}}
	if !reflect.DeepEqual(interaction.Choices, wantChoices) {
		t.Fatalf("choices = %#v, want %#v", interaction.Choices, wantChoices)
	}
	if stdin.String() != "" {
		t.Fatalf("stdin before response = %q", stdin.String())
	}
	if err := interaction.Respond(context.Background(), Response{ChoiceIDs: []string{"Safe"}}); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"type": "extension_ui_response", "id": "dialog-1", "value": "Safe"}
	if got := decodeJSONLines(t, stdin.String()); len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Fatalf("response = %#v, want %#v", got, want)
	}
}

func TestRuntimePublishesConfirmInteraction(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		response Response
		want     map[string]any
	}{
		{name: "yes", response: Response{ChoiceIDs: []string{"yes"}}, want: map[string]any{"type": "extension_ui_response", "id": "dialog-1", "confirmed": true}},
		{name: "no", response: Response{ChoiceIDs: []string{"no"}}, want: map[string]any{"type": "extension_ui_response", "id": "dialog-1", "confirmed": false}},
		{name: "cancel", response: Response{Cancel: true}, want: map[string]any{"type": "extension_ui_response", "id": "dialog-1", "cancelled": true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			stdin := &recordingWriteCloser{}
			var interaction Interaction
			runtime := NewRuntime(stdin, RuntimeCallbacks{Interaction: func(event Interaction) { interaction = event }})
			runtime.HandleLine("{\"type\":\"extension_ui_request\",\"id\":\"dialog-1\",\"method\":\"confirm\",\"title\":\"Run command?\",\"message\":\"go test ./...\"}")

			if interaction.Kind != "permission" || interaction.Title != "Run command?" || interaction.Prompt != "go test ./..." {
				t.Fatalf("interaction = %#v", interaction)
			}
			if got := piChoiceIDs(interaction.Choices); !reflect.DeepEqual(got, []string{"yes", "no"}) {
				t.Fatalf("choices = %#v", got)
			}
			if err := interaction.Respond(context.Background(), tt.response); err != nil {
				t.Fatal(err)
			}
			if got := decodeJSONLines(t, stdin.String()); len(got) != 1 || !reflect.DeepEqual(got[0], tt.want) {
				t.Fatalf("response = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestRuntimePublishesTextAndEditorInteractions(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		line       string
		wantKind   string
		wantTitle  string
		wantPrompt string
	}{
		{name: "input", line: "{\"type\":\"extension_ui_request\",\"id\":\"dialog-1\",\"method\":\"input\",\"title\":\"Branch name\",\"placeholder\":\"feature/name\"}", wantKind: "text", wantTitle: "Branch name", wantPrompt: "feature/name"},
		{name: "editor", line: "{\"type\":\"extension_ui_request\",\"id\":\"dialog-1\",\"method\":\"editor\",\"title\":\"Edit message\",\"prefill\":\"Initial text\"}", wantKind: "editor", wantTitle: "Edit message", wantPrompt: "Initial text"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			stdin := &recordingWriteCloser{}
			var interaction Interaction
			runtime := NewRuntime(stdin, RuntimeCallbacks{Interaction: func(event Interaction) { interaction = event }})
			runtime.HandleLine(tt.line)

			if interaction.Kind != tt.wantKind || interaction.Title != tt.wantTitle || interaction.Prompt != tt.wantPrompt || !interaction.AllowText {
				t.Fatalf("interaction = %#v", interaction)
			}
			if err := interaction.Respond(context.Background(), Response{Text: "updated"}); err != nil {
				t.Fatal(err)
			}
			want := map[string]any{"type": "extension_ui_response", "id": "dialog-1", "value": "updated"}
			if got := decodeJSONLines(t, stdin.String()); len(got) != 1 || !reflect.DeepEqual(got[0], want) {
				t.Fatalf("response = %#v, want %#v", got, want)
			}
		})
	}
}

func TestRuntimeIgnoresNonDialogExtensionUIRequests(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	var interactions []Interaction
	runtime := NewRuntime(stdin, RuntimeCallbacks{Interaction: func(event Interaction) { interactions = append(interactions, event) }})
	runtime.HandleLine("{\"type\":\"extension_ui_request\",\"id\":\"status-1\",\"method\":\"setStatus\",\"statusKey\":\"work\",\"statusText\":\"running\"}")

	if len(interactions) != 0 {
		t.Fatalf("interactions = %#v, want none", interactions)
	}
	if stdin.String() != "" {
		t.Fatalf("stdin = %q, want no response", stdin.String())
	}
}

func TestRuntimeRejectsInvalidDialogResponse(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	var interaction Interaction
	runtime := NewRuntime(stdin, RuntimeCallbacks{Interaction: func(event Interaction) { interaction = event }})
	runtime.HandleLine("{\"type\":\"extension_ui_request\",\"id\":\"dialog-1\",\"method\":\"select\",\"title\":\"Choose\",\"options\":[\"One\"]}")

	if err := interaction.Respond(context.Background(), Response{ChoiceIDs: []string{"Two"}}); err == nil {
		t.Fatal("invalid response succeeded")
	}
	if stdin.String() != "" {
		t.Fatalf("stdin = %q, want no response", stdin.String())
	}
}

func piChoiceIDs(choices []Choice) []string {
	ids := make([]string, len(choices))
	for i, choice := range choices {
		ids[i] = choice.ID
	}
	return ids
}
