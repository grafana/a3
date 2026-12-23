package providers

import "slices"

// Question is one question of a CLI's own question prompt, such as Claude
// Code's AskUserQuestion or Codex's requestUserInput. A prompt asks all its
// questions together and takes one answer for each.
type Question struct {
	// ID keys the question's answer. It is the CLI's own key: Claude Code
	// keys answers by the question text, Codex by its question ID.
	ID          string
	Header      string
	Text        string
	Options     []QuestionOption
	MultiSelect bool
	// AllowText accepts the user's own answer besides the options.
	AllowText bool
	// Secret keeps the answer out of everything but the CLI's input.
	Secret bool
}

// QuestionOption is one answer a question offers. Its label is also the
// value the CLI gets back.
type QuestionOption struct {
	Label       string
	Description string
}

// QuestionAnswer answers one Question: the labels of the picked options, and
// the user's own text when the question allows it.
type QuestionAnswer struct {
	Selected []string
	Text     string
}

// Values lists the picked labels, then the user's own text.
func (a QuestionAnswer) Values() []string {
	values := slices.Clone(a.Selected)
	if a.Text != "" {
		values = append(values, a.Text)
	}
	return values
}

// QuestionAnswersInvalid returns why answers do not answer questions, or ""
// when each question has one valid answer. The reason never holds an answer.
func QuestionAnswersInvalid(questions []Question, answers map[string]QuestionAnswer) string {
	if len(answers) != len(questions) {
		return "every question needs one answer"
	}
	for _, question := range questions {
		answer, ok := answers[question.ID]
		if !ok {
			return "every question needs one answer"
		}
		if reason := questionAnswerInvalid(question, answer); reason != "" {
			return reason
		}
	}
	return ""
}

func questionAnswerInvalid(question Question, answer QuestionAnswer) string {
	if len(answer.Selected) == 0 && answer.Text == "" {
		return "an answer is empty"
	}
	if answer.Text != "" && !question.AllowText {
		return "text is not allowed"
	}
	if !question.MultiSelect && len(answer.Values()) > 1 {
		return "multiple answers are not allowed"
	}
	for i, label := range answer.Selected {
		if slices.Contains(answer.Selected[:i], label) {
			return "duplicate option"
		}
		if !slices.ContainsFunc(question.Options, func(option QuestionOption) bool { return option.Label == label }) {
			return "option was not offered"
		}
	}
	return ""
}
