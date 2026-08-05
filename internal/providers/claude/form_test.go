package claude

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/grafana/a3/internal/providers"
)

func TestClaudeFormSupportsUnderstoodJSONSchemaFields(t *testing.T) {
	t.Parallel()

	schema := json.RawMessage(`{
		"type":"object",
		"required":["approved","count","email","environment","ratio","tags","tier"],
		"properties":{
			"approved":{"type":"boolean","title":"Approve"},
			"count":{"type":"integer","title":"Count","minimum":1,"maximum":5},
			"email":{"type":"string","title":"Email","format":"email"},
			"environment":{"type":"string","title":"Environment","enum":["stage","prod"],"enumNames":["Staging","Production"]},
			"ratio":{"type":"number","title":"Ratio","minimum":0.5,"maximum":2.5},
			"tags":{"type":"array","title":"Tags","items":{"type":"string","enum":["blue","green"]},"minItems":1,"maxItems":2},
			"tier":{"type":"string","title":"Tier","oneOf":[{"const":"free","title":"Free"},{"const":"paid","title":"Paid"}]}
		}
	}`)
	fields, questions, err := parseClaudeForm(schema)
	if err != nil {
		t.Fatal(err)
	}
	wantKinds := []providers.InteractionQuestionKind{
		providers.InteractionQuestionConfirm,
		providers.InteractionQuestionText,
		providers.InteractionQuestionText,
		providers.InteractionQuestionSelect,
		providers.InteractionQuestionText,
		providers.InteractionQuestionMultiSelect,
		providers.InteractionQuestionSelect,
	}
	gotKinds := make([]providers.InteractionQuestionKind, len(questions))
	for index, question := range questions {
		gotKinds[index] = question.Kind
		if !question.Required {
			t.Fatalf("question %d is optional, want required", index)
		}
	}
	if !reflect.DeepEqual(gotKinds, wantKinds) {
		t.Fatalf("question kinds = %#v, want %#v", gotKinds, wantKinds)
	}

	content, err := claudeFormContent(fields, []providers.InteractionAnswer{
		{Question: 0, Values: []string{"true"}},
		{Question: 1, Values: []string{"3"}},
		{Question: 2, Values: []string{"ada@example.test"}},
		{Question: 3, Options: []int{1}},
		{Question: 4, Values: []string{"1.25"}},
		{Question: 5, Options: []int{0, 1}},
		{Question: 6, Options: []int{1}},
	})
	if err != nil {
		t.Fatal(err)
	}
	wantContent := map[string]any{
		"approved": true, "count": int64(3), "email": "ada@example.test",
		"environment": "prod", "ratio": 1.25, "tags": []string{"blue", "green"}, "tier": "paid",
	}
	if !reflect.DeepEqual(content, wantContent) {
		t.Fatalf("content = %#v, want %#v", content, wantContent)
	}
}

func TestClaudeFormValidationRejectsInvalidAnswersWithoutValuesInErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		schema string
		answer providers.InteractionAnswer
	}{
		{name: "integer below minimum", schema: `{"type":"integer","minimum":2}`, answer: providers.InteractionAnswer{Values: []string{"1"}}},
		{name: "number above maximum", schema: `{"type":"number","maximum":2}`, answer: providers.InteractionAnswer{Values: []string{"3"}}},
		{name: "short string", schema: `{"type":"string","minLength":16}`, answer: providers.InteractionAnswer{Values: []string{"S3CR3T"}}},
		{name: "invalid email", schema: `{"type":"string","format":"email"}`, answer: providers.InteractionAnswer{Values: []string{"private-invalid-email"}}},
		{name: "too few selections", schema: `{"type":"array","items":{"type":"string","enum":["a","b"]},"minItems":2}`, answer: providers.InteractionAnswer{Options: []int{0}}},
		{name: "duplicate selections", schema: `{"type":"array","items":{"type":"string","enum":["a","b"]}}`, answer: providers.InteractionAnswer{Options: []int{0, 0}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			raw := json.RawMessage(`{"type":"object","required":["value"],"properties":{"value":` + test.schema + `}}`)
			fields, _, err := parseClaudeForm(raw)
			if err != nil {
				t.Fatal(err)
			}
			answer := test.answer
			answer.Question = 0
			_, err = claudeFormContent(fields, []providers.InteractionAnswer{answer})
			if err == nil {
				t.Fatal("invalid answer was accepted")
			}
			for _, value := range answer.Values {
				if value != "" && strings.Contains(err.Error(), value) {
					t.Fatalf("validation error leaked answer %q: %v", value, err)
				}
			}
		})
	}
}

func TestClaudeFormParserFailsClosed(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		schema string
	}{
		{name: "unknown root field", schema: `{"type":"object","properties":{"x":{"type":"string"}},"future":true}`},
		{name: "unknown property type", schema: `{"type":"object","properties":{"x":{"type":"object"}}}`},
		{name: "impossible numeric bounds", schema: `{"type":"object","properties":{"x":{"type":"number","minimum":2,"maximum":1}}}`},
		{name: "impossible length bounds", schema: `{"type":"object","properties":{"x":{"type":"string","minLength":2,"maxLength":1}}}`},
		{name: "unknown required property", schema: `{"type":"object","required":["missing"],"properties":{"x":{"type":"string"}}}`},
		{name: "duplicate required property", schema: `{"type":"object","required":["x","x"],"properties":{"x":{"type":"string"}}}`},
		{name: "invalid enum labels", schema: `{"type":"object","properties":{"x":{"type":"string","enum":["a","b"],"enumNames":["A"]}}}`},
		{name: "invalid default", schema: `{"type":"object","properties":{"x":{"type":"integer","default":"not-an-integer"}}}`},
		{name: "ambiguous titles", schema: `{"type":"object","properties":{"a":{"type":"string","title":"Choice"},"b":{"type":"string","title":"Choice\u202e"}}}`},
		{name: "ambiguous option labels", schema: `{"type":"object","properties":{"x":{"type":"string","enum":["a","b"],"enumNames":["Choice","Choice\u202e"]}}}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, _, err := parseClaudeForm(json.RawMessage(test.schema)); err == nil {
				t.Fatal("invalid schema was accepted")
			}
		})
	}
}

func TestClaudeFormOptionalFieldsMayBeOmitted(t *testing.T) {
	t.Parallel()

	fields, questions, err := parseClaudeForm(json.RawMessage(`{"type":"object","properties":{"optional":{"type":"string"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(questions) != 1 || questions[0].Required {
		t.Fatalf("questions = %#v, want one optional question", questions)
	}
	content, err := claudeFormContent(fields, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(content) != 0 {
		t.Fatalf("content = %#v, want empty", content)
	}
}
