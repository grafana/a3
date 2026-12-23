package a3

import (
	"errors"
	"slices"

	"github.com/grafana/a3/internal/providers"
	provideracp "github.com/grafana/a3/internal/providers/acp"
	"github.com/grafana/a3/internal/providers/antigravity"
)

// InteractionKindQuestion asks the caller the questions of
// InteractionEvent.Questions together, such as Claude Code's
// AskUserQuestion. The caller answers each in InteractionResponse.Answers, or
// cancels the prompt.
const InteractionKindQuestion InteractionKind = "question"

// InteractionQuestion is one question of a question interaction.
type InteractionQuestion struct {

	// ID keys the question's answer in InteractionResponse.Answers.
	ID string `json:"id"`
	// Header is a short label of the question, such as "Database".
	Header string `json:"header"`
	// Text is the question itself.
	Text string `json:"text"`
	// Options are the answers the provider offers. A question without options
	// takes text only.
	Options []QuestionOption `json:"options"`
	// MultiSelect accepts more than one option, and text with them.
	MultiSelect bool `json:"multiSelect"`
	// AllowText accepts the caller's own answer besides the options.
	AllowText bool `json:"allowText"`
	// Secret keeps this question's answer out of streams, replay, hooks and
	// logs. The interaction is secret when one of its questions is.
	Secret bool `json:"secret"`
}

// QuestionOption is one answer a question offers.
type QuestionOption struct {

	// Label is the answer's text, and the value the provider gets back.
	Label string `json:"label"`
	// Description explains the answer.
	Description string `json:"description"`
}

// QuestionAnswer answers one InteractionQuestion.
type QuestionAnswer struct {
	// Selected are the labels of the picked options.
	Selected []string `json:"selected,omitempty"`
	// Text is the caller's own answer; it needs AllowText.
	Text string `json:"text,omitempty"`
}

func interactionQuestions(questions []providers.Question) []InteractionQuestion {
	if len(questions) == 0 {
		return nil
	}
	result := make([]InteractionQuestion, len(questions))
	for i, question := range questions {
		options := make([]QuestionOption, len(question.Options))
		for j, option := range question.Options {
			options[j] = QuestionOption{Label: option.Label, Description: option.Description}
		}
		result[i] = InteractionQuestion{
			ID: question.ID, Header: question.Header, Text: question.Text, Options: options,
			MultiSelect: question.MultiSelect, AllowText: question.AllowText, Secret: question.Secret,
		}
	}
	return result
}

func providerQuestions(questions []InteractionQuestion) []providers.Question {
	result := make([]providers.Question, len(questions))
	for i, question := range questions {
		options := make([]providers.QuestionOption, len(question.Options))
		for j, option := range question.Options {
			options[j] = providers.QuestionOption{Label: option.Label, Description: option.Description}
		}
		result[i] = providers.Question{
			ID: question.ID, Header: question.Header, Text: question.Text, Options: options,
			MultiSelect: question.MultiSelect, AllowText: question.AllowText, Secret: question.Secret,
		}
	}
	return result
}

func providerAnswers(answers map[string]QuestionAnswer) map[string]providers.QuestionAnswer {
	if answers == nil {
		return nil
	}
	result := make(map[string]providers.QuestionAnswer, len(answers))
	for id, answer := range answers {
		result[id] = providers.QuestionAnswer{Selected: slices.Clone(answer.Selected), Text: answer.Text}
	}
	return result
}

// ValidateQuestionAnswers reports whether answers answer each of questions
// once, as a question interaction takes them: picked labels among the
// options, at most one answer unless MultiSelect, text only with AllowText.
// The error never holds an answer.
func ValidateQuestionAnswers(questions []InteractionQuestion, answers map[string]QuestionAnswer) error {
	if reason := providers.QuestionAnswersInvalid(providerQuestions(questions), providerAnswers(answers)); reason != "" {
		return errors.New(reason)
	}
	return nil
}

// validateQuestionResponse returns why response does not answer a question
// interaction, or "" when it does. The reason never holds an answer.
func validateQuestionResponse(event InteractionEvent, response InteractionResponse) string {
	if response.Text != "" || len(response.ChoiceIDs) != 0 {
		return "a question takes answers, not text or choices"
	}
	if response.Cancel {
		if len(response.Answers) != 0 {
			return "cancellation cannot include answers"
		}
		return ""
	}
	return providers.QuestionAnswersInvalid(providerQuestions(event.Questions), providerAnswers(response.Answers))
}

func cloneQuestions(questions []InteractionQuestion) []InteractionQuestion {
	if questions == nil {
		return nil
	}
	cloned := slices.Clone(questions)
	for i := range cloned {
		cloned[i].Options = slices.Clone(cloned[i].Options)
	}
	return cloned
}

func cloneAnswers(answers map[string]QuestionAnswer) map[string]QuestionAnswer {
	if answers == nil {
		return nil
	}
	cloned := make(map[string]QuestionAnswer, len(answers))
	for id, answer := range answers {
		cloned[id] = QuestionAnswer{Selected: slices.Clone(answer.Selected), Text: answer.Text}
	}
	return cloned
}

// acpPendingQuestionTool is the provider's own question tool that the next
// prompt answers, or nil.
func acpPendingQuestionTool(provider Provider) *provideracp.PendingQuestionTool {
	if provider != Antigravity {
		return nil
	}
	return &provideracp.PendingQuestionTool{Name: antigravity.QuestionTool, Title: antigravity.QuestionToolTitle}
}
