package claude

// Grafana-local patch tests; not in upstream github.com/grafana/a3: the caller answers
// AskUserQuestion's own questions.

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/grafana/a3/internal/providers"
)

const askUserQuestionLine = `{"type":"control_request","request_id":"ask-2","request":{"subtype":"can_use_tool","tool_name":"AskUserQuestion","input":{"questions":[` +
	`{"question":"Which database?","header":"Database","multiSelect":false,"options":[{"label":"Postgres (Recommended)","description":"Relational"},{"label":"SQLite","description":"File"}]},` +
	`{"question":"Which checks?","header":"Checks","multiSelect":true,"options":[{"label":"Lint"},{"label":"Test"}]}]}}}`

func TestAskUserQuestionShowsItsQuestions(t *testing.T) {
	interaction := capturePermissionInteraction(t, askUserQuestionLine)
	if interaction.Kind != "question" || len(interaction.Choices) != 0 {
		t.Fatalf("kind = %q with %d choices, want question without choices", interaction.Kind, len(interaction.Choices))
	}
	want := []providers.Question{
		{
			ID: "Which database?", Header: "Database", Text: "Which database?", AllowText: true,
			Options: []providers.QuestionOption{{Label: "Postgres (Recommended)", Description: "Relational"}, {Label: "SQLite", Description: "File"}},
		},
		{
			ID: "Which checks?", Header: "Checks", Text: "Which checks?", AllowText: true, MultiSelect: true,
			Options: []providers.QuestionOption{{Label: "Lint"}, {Label: "Test"}},
		},
	}
	if !reflect.DeepEqual(interaction.Questions, want) {
		t.Fatalf("questions = %#v, want %#v", interaction.Questions, want)
	}
}

func TestAskUserQuestionAnswersGoInTheToolInput(t *testing.T) {
	interaction, stdin := capturePermissionInteractionStdin(t, askUserQuestionLine)
	err := interaction.Respond(t.Context(), Response{Answers: map[string]providers.QuestionAnswer{
		"Which database?": {Text: "MySQL"},
		"Which checks?":   {Selected: []string{"Lint", "Test"}, Text: "Vet"},
	}})
	if err != nil {
		t.Fatalf("Respond() error = %v", err)
	}
	var reply struct {
		Response struct {
			RequestID string `json:"request_id"`
			Response  struct {
				Behavior     string `json:"behavior"`
				UpdatedInput struct {
					Questions []any             `json:"questions"`
					Answers   map[string]string `json:"answers"`
				} `json:"updatedInput"`
			} `json:"response"`
		} `json:"response"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(stdin.Bytes()), &reply); err != nil {
		t.Fatalf("decode response %q: %v", stdin.String(), err)
	}
	got := reply.Response
	if got.RequestID != "ask-2" || got.Response.Behavior != "allow" {
		t.Fatalf("response = %+v, want allow for ask-2", got)
	}
	if len(got.Response.UpdatedInput.Questions) != 2 {
		t.Fatalf("updated input keeps %d questions, want 2", len(got.Response.UpdatedInput.Questions))
	}
	want := map[string]string{"Which database?": "MySQL", "Which checks?": "Lint, Test, Vet"}
	if !reflect.DeepEqual(got.Response.UpdatedInput.Answers, want) {
		t.Fatalf("answers = %v, want %v", got.Response.UpdatedInput.Answers, want)
	}
}

func TestAskUserQuestionRejectsAnOptionItDidNotOffer(t *testing.T) {
	interaction, stdin := capturePermissionInteractionStdin(t, askUserQuestionLine)
	err := interaction.Respond(t.Context(), Response{Answers: map[string]providers.QuestionAnswer{
		"Which database?": {Selected: []string{"Oracle"}},
		"Which checks?":   {Selected: []string{"Lint"}},
	}})
	if err == nil {
		t.Fatal("Respond() accepted an option the question did not offer")
	}
	if stdin.Len() != 0 {
		t.Fatalf("wrote %q for an invalid answer", stdin.String())
	}
	// The prompt still waits for a valid answer.
	err = interaction.Respond(t.Context(), Response{Answers: map[string]providers.QuestionAnswer{
		"Which database?": {Selected: []string{"SQLite"}},
		"Which checks?":   {Selected: []string{"Lint"}},
	}})
	if err != nil {
		t.Fatalf("Respond() after an invalid answer: %v", err)
	}
}

func TestAskUserQuestionCancelDeniesWithoutInterrupt(t *testing.T) {
	interaction, stdin := capturePermissionInteractionStdin(t, askUserQuestionLine)
	if err := interaction.Respond(t.Context(), Response{Cancel: true}); err != nil {
		t.Fatalf("Respond() error = %v", err)
	}
	var reply struct {
		Response struct {
			Response map[string]any `json:"response"`
		} `json:"response"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(stdin.Bytes()), &reply); err != nil {
		t.Fatalf("decode cancel response: %v", err)
	}
	if reply.Response.Response["behavior"] != "deny" || reply.Response.Response["interrupt"] != nil {
		t.Fatalf("cancel = %v, want a deny without interrupt", reply.Response.Response)
	}
}
