package a3

// Grafana-local patch tests; not in upstream github.com/grafana/a3.

import (
	"context"
	"testing"

	"github.com/grafana/a3/internal/providers"
	provideracp "github.com/grafana/a3/internal/providers/acp"
)

func TestValidateQuestionResponse(t *testing.T) {
	event := InteractionEvent{Kind: InteractionKindQuestion, Questions: []InteractionQuestion{
		{ID: "db", Options: []QuestionOption{{Label: "Postgres"}, {Label: "SQLite"}}, AllowText: true},
		{ID: "checks", Options: []QuestionOption{{Label: "Lint"}, {Label: "Test"}}, MultiSelect: true},
	}}
	tests := []struct {
		name     string
		response InteractionResponse
		valid    bool
	}{
		{name: "cancel", response: InteractionResponse{Cancel: true}, valid: true},
		{name: "options and text", valid: true, response: InteractionResponse{Answers: map[string]QuestionAnswer{
			"db": {Text: "MySQL"}, "checks": {Selected: []string{"Lint", "Test"}},
		}}},
		{name: "a missing answer", response: InteractionResponse{Answers: map[string]QuestionAnswer{
			"db": {Selected: []string{"Postgres"}},
		}}},
		{name: "an unknown question", response: InteractionResponse{Answers: map[string]QuestionAnswer{
			"db": {Selected: []string{"Postgres"}}, "other": {Selected: []string{"Lint"}},
		}}},
		{name: "two answers to a single-select question", response: InteractionResponse{Answers: map[string]QuestionAnswer{
			"db": {Selected: []string{"Postgres"}, Text: "MySQL"}, "checks": {Selected: []string{"Lint"}},
		}}},
		{name: "text where none is allowed", response: InteractionResponse{Answers: map[string]QuestionAnswer{
			"db": {Selected: []string{"Postgres"}}, "checks": {Text: "Vet"},
		}}},
		{name: "an option not offered", response: InteractionResponse{Answers: map[string]QuestionAnswer{
			"db": {Selected: []string{"Oracle"}}, "checks": {Selected: []string{"Lint"}},
		}}},
		{name: "an empty answer", response: InteractionResponse{Answers: map[string]QuestionAnswer{
			"db": {}, "checks": {Selected: []string{"Lint"}},
		}}},
		{name: "a choice", response: InteractionResponse{ChoiceIDs: []string{"allow"}}},
		{name: "a cancel with answers", response: InteractionResponse{Cancel: true, Answers: map[string]QuestionAnswer{
			"db": {Text: "MySQL"},
		}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			reason := validateInteractionResponse(event, test.response)
			if (reason == "") != test.valid {
				t.Fatalf("validateInteractionResponse() = %q, want valid %v", reason, test.valid)
			}
		})
	}
}

func TestAnswersNeedAQuestionInteraction(t *testing.T) {
	event := InteractionEvent{Kind: InteractionKindPermission, Choices: []InteractionChoice{{ID: "allow"}}}
	response := InteractionResponse{ChoiceIDs: []string{"allow"}, Answers: map[string]QuestionAnswer{"q": {Text: "x"}}}
	if reason := validateInteractionResponse(event, response); reason == "" {
		t.Fatal("a permission prompt accepted answers")
	}
}

func TestCloneInteractionResponseCopiesAnswers(t *testing.T) {
	response := InteractionResponse{Answers: map[string]QuestionAnswer{"q": {Selected: []string{"a"}}}}
	cloned := cloneInteractionResponse(response)
	cloned.Answers["q"].Selected[0] = "b"
	if response.Answers["q"].Selected[0] != "a" {
		t.Fatal("the clone shares the answer's labels")
	}
}

func TestACPQuestionInteractionCarriesQuestionsAndAnswers(t *testing.T) {
	var got provideracp.Response
	interaction := acpProviderInteraction(provideracp.Interaction{
		ID: "call_q", Kind: "question",
		Questions: []providers.Question{{ID: "q1", Text: "Which drink?", Options: []providers.QuestionOption{{Label: "Tea"}}}},
		Respond: func(_ context.Context, response provideracp.Response) error {
			got = response
			return nil
		},
	})
	if len(interaction.Event.Questions) != 1 || interaction.Event.Questions[0].Options[0].Label != "Tea" {
		t.Fatalf("questions = %+v", interaction.Event.Questions)
	}
	if err := interaction.Reply(t.Context(), InteractionResponse{Answers: map[string]QuestionAnswer{"q1": {Selected: []string{"Tea"}}}}); err != nil {
		t.Fatal(err)
	}
	if answer := got.Answers["q1"]; len(answer.Selected) != 1 || answer.Selected[0] != "Tea" {
		t.Fatalf("answers = %+v", got.Answers)
	}
}

func TestFeedbackNeedsOneDenyChoiceOfAPromptThatTakesIt(t *testing.T) {
	choices := []InteractionChoice{
		{ID: "allow", PermissionEffect: PermissionEffectAllowOnce},
		{ID: "deny", PermissionEffect: PermissionEffectDenyOnce},
	}
	takes := InteractionEvent{Kind: InteractionKindPermission, Choices: choices, Feedback: true}
	for name, tc := range map[string]struct {
		event    InteractionEvent
		response InteractionResponse
		valid    bool
	}{
		"a deny with feedback":    {takes, InteractionResponse{ChoiceIDs: []string{"deny"}, Feedback: "no"}, true},
		"an allow with feedback":  {takes, InteractionResponse{ChoiceIDs: []string{"allow"}, Feedback: "no"}, false},
		"a cancel with feedback":  {takes, InteractionResponse{Cancel: true, Feedback: "no"}, false},
		"a prompt without it":     {InteractionEvent{Kind: InteractionKindPermission, Choices: choices}, InteractionResponse{ChoiceIDs: []string{"deny"}, Feedback: "no"}, false},
		"a deny without feedback": {takes, InteractionResponse{ChoiceIDs: []string{"deny"}}, true},
	} {
		t.Run(name, func(t *testing.T) {
			reason := validateInteractionResponse(tc.event, tc.response)
			if (reason == "") != tc.valid {
				t.Fatalf("reason = %q, want valid %v", reason, tc.valid)
			}
		})
	}
}

func TestIndividualCodexQuestionAcceptsTypedAnswer(t *testing.T) {
	event := InteractionEvent{Kind: InteractionKindSelection, Questions: []InteractionQuestion{{ID: "q", Options: []QuestionOption{{Label: "Yes"}}}}, Choices: []InteractionChoice{{ID: "Yes"}}}
	response := InteractionResponse{Answers: map[string]QuestionAnswer{"q": {Selected: []string{"Yes"}}}}
	if reason := validateInteractionResponse(event, response); reason != "" {
		t.Fatal(reason)
	}
}

func TestSecretQuestionProtectsTheWholeInteraction(t *testing.T) {
	event := InteractionEvent{Questions: []InteractionQuestion{{ID: "token", Secret: true}}, Response: &InteractionResponse{Answers: map[string]QuestionAnswer{"token": {Text: "credential-secret"}}}}
	clone := cloneInteractionEvent(event)
	if !clone.Secret || clone.Response != nil {
		t.Fatalf("secret question exposed its response: %+v", clone)
	}
}
