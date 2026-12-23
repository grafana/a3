package codexapp

// Grafana-local patch tests; not in upstream github.com/grafana/a3: the questions of
// one requestUserInput request are one question prompt.

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/grafana/a3/internal/providers"
)

const twoQuestionRequest = `{"id":7,"method":"item/tool/requestUserInput","params":{"threadId":"","itemId":"item-1","questions":[` +
	`{"id":"db","header":"Database","question":"Which database?","isOther":true,"options":[{"label":"Postgres","description":"Relational"},{"label":"SQLite"}]},` +
	`{"id":"name","header":"Name","question":"What name?"}]}}`

func captureUserInput(t *testing.T, line string) (Interaction, *bytes.Buffer) {
	t.Helper()
	var stdin bytes.Buffer
	var captured []Interaction
	runtime := New(&stdin, Config{GroupQuestions: true}, Callbacks{Interaction: func(interaction Interaction) {
		captured = append(captured, interaction)
	}})
	runtime.HandleLine(line)
	if len(captured) != 1 {
		t.Fatalf("got %d interactions, want 1", len(captured))
	}
	return captured[0], &stdin
}

func TestUserInputQuestionsShareOnePrompt(t *testing.T) {
	interaction, _ := captureUserInput(t, twoQuestionRequest)
	if interaction.ID != "item-1" || interaction.Kind != "question" {
		t.Fatalf("interaction = %q %q, want item-1 question", interaction.ID, interaction.Kind)
	}
	want := []providers.Question{
		{
			ID: "db", Header: "Database", Text: "Which database?", AllowText: true,
			Options: []providers.QuestionOption{{Label: "Postgres", Description: "Relational"}, {Label: "SQLite"}},
		},
		{ID: "name", Header: "Name", Text: "What name?", AllowText: true, Options: []providers.QuestionOption{}},
	}
	if !reflect.DeepEqual(interaction.Questions, want) {
		t.Fatalf("questions = %#v, want %#v", interaction.Questions, want)
	}
}

func TestUserInputAnswersGoInOneResult(t *testing.T) {
	interaction, stdin := captureUserInput(t, twoQuestionRequest)
	err := interaction.Respond(t.Context(), Response{Answers: map[string]providers.QuestionAnswer{
		"db":   {Selected: []string{"Postgres"}},
		"name": {Text: "orders"},
	}})
	if err != nil {
		t.Fatalf("Respond() error = %v", err)
	}
	var reply struct {
		ID     int `json:"id"`
		Result struct {
			Answers map[string]struct {
				Answers []string `json:"answers"`
			} `json:"answers"`
		} `json:"result"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(stdin.Bytes()), &reply); err != nil {
		t.Fatalf("decode result %q: %v", stdin.String(), err)
	}
	if reply.ID != 7 {
		t.Fatalf("result id = %d, want 7", reply.ID)
	}
	if got := reply.Result.Answers["db"].Answers; !reflect.DeepEqual(got, []string{"Postgres"}) {
		t.Errorf("db answers = %v, want [Postgres]", got)
	}
	if got := reply.Result.Answers["name"].Answers; !reflect.DeepEqual(got, []string{"orders"}) {
		t.Errorf("name answers = %v, want [orders]", got)
	}
	if err := interaction.Respond(t.Context(), Response{Cancel: true}); !errors.Is(err, ErrInteractionResponded) {
		t.Fatalf("second Respond() error = %v, want ErrInteractionResponded", err)
	}
}

func TestUserInputRejectsAnIncompleteAnswer(t *testing.T) {
	interaction, stdin := captureUserInput(t, twoQuestionRequest)
	err := interaction.Respond(t.Context(), Response{Answers: map[string]providers.QuestionAnswer{
		"db": {Selected: []string{"MySQL"}}, "name": {Text: "orders"},
	}})
	if !errors.Is(err, ErrInvalidInteractionResponse) {
		t.Fatalf("Respond() error = %v, want ErrInvalidInteractionResponse", err)
	}
	if stdin.Len() != 0 {
		t.Fatalf("wrote %q for an invalid answer", stdin.String())
	}
}

func TestUserInputCancelDeclinesTheRequest(t *testing.T) {
	interaction, stdin := captureUserInput(t, twoQuestionRequest)
	if err := interaction.Respond(t.Context(), Response{Cancel: true}); err != nil {
		t.Fatalf("Respond() error = %v", err)
	}
	if !strings.Contains(stdin.String(), `"error"`) || !strings.Contains(stdin.String(), `"id":7`) {
		t.Fatalf("cancel wrote %q, want an error result for request 7", stdin.String())
	}
}

func TestUserInputSecretQuestionMakesThePromptSecret(t *testing.T) {
	interaction, _ := captureUserInput(t, `{"id":8,"method":"item/tool/requestUserInput","params":{"itemId":"item-2","questions":[`+
		`{"id":"token","question":"Token?","isSecret":true}]}}`)
	if !interaction.Secret || !interaction.Questions[0].Secret {
		t.Fatalf("interaction secret = %v, question secret = %v, want both", interaction.Secret, interaction.Questions[0].Secret)
	}
}
