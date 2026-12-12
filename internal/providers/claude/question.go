package claude

import (
	"maps"
	"strings"

	"github.com/grafana/a3/internal/providers"
)

// askUserQuestions reads the questions of an AskUserQuestion input:
// {"questions": [{"question", "header", "options": [{"label",
// "description"}], "multiSelect"}]}. Claude Code keys each answer by the
// question text and always lets the user type their own answer.
func askUserQuestions(input map[string]any) []providers.Question {
	raw, _ := input["questions"].([]any)
	questions := make([]providers.Question, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, item := range raw {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		text := strings.TrimSpace(stringField(entry, "question"))
		if text == "" || seen[text] {
			continue
		}
		seen[text] = true
		question := providers.Question{
			ID: text, Header: strings.TrimSpace(stringField(entry, "header")), Text: text,
			AllowText: true,
		}
		question.MultiSelect, _ = entry["multiSelect"].(bool)
		options, _ := entry["options"].([]any)
		for _, rawOption := range options {
			option, ok := rawOption.(map[string]any)
			if !ok {
				continue
			}
			label := stringField(option, "label")
			if strings.TrimSpace(label) == "" {
				continue
			}
			question.Options = append(question.Options, providers.QuestionOption{
				Label: label, Description: strings.TrimSpace(stringField(option, "description")),
			})
		}
		questions = append(questions, question)
	}
	return questions
}

// askUserAnswerInput is the AskUserQuestion input that carries the user's
// answers, the way Claude Code's own question dialog fills it: "answers" maps
// each question text to the answer, with the picked labels of a multi-select
// question joined by ", ".
func askUserAnswerInput(input map[string]any, answers map[string]providers.QuestionAnswer) map[string]any {
	updated := maps.Clone(input)
	if updated == nil {
		updated = map[string]any{}
	}
	byQuestion := make(map[string]any, len(answers))
	for question, answer := range answers {
		byQuestion[question] = strings.Join(answer.Values(), ", ")
	}
	updated["answers"] = byQuestion
	return updated
}

func stringField(entry map[string]any, key string) string {
	value, _ := entry[key].(string)
	return value
}
