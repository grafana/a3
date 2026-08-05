package aiui

import (
	"time"

	"github.com/grafana/a3"
)

const (
	interactionToolName = "a3_interaction"
	approvalToolName    = "a3_approval"
)

type interactionResponsePayload struct {
	InteractionID string `json:"interactionId"`
	interactionOutputPayload
}

type interactionOutputPayload struct {
	DecisionID string                     `json:"decisionId,omitempty"`
	Answers    []interactionAnswerPayload `json:"answers,omitempty"`
	Cancel     bool                       `json:"cancel,omitempty"`
}

type interactionAnswerPayload struct {
	QuestionID string   `json:"questionId"`
	Values     []string `json:"values"`
}

type interactionInput struct {
	ID        string                    `json:"id"`
	Provider  a3.Provider               `json:"provider"`
	Kind      a3.InteractionKind        `json:"kind"`
	Title     string                    `json:"title"`
	Message   string                    `json:"message"`
	Decisions []interactionDecisionData `json:"decisions"`
	Questions []interactionQuestionData `json:"questions"`
	Context   interactionContextData    `json:"context"`
}

type interactionData struct {
	Provider  a3.Provider               `json:"provider"`
	Kind      a3.InteractionKind        `json:"kind"`
	State     a3.InteractionState       `json:"state"`
	Title     string                    `json:"title"`
	Message   string                    `json:"message"`
	Decisions []interactionDecisionData `json:"decisions"`
	Questions []interactionQuestionData `json:"questions"`
	Context   interactionContextData    `json:"context"`
	Deadline  time.Time                 `json:"deadline"`
	Time      time.Time                 `json:"time"`
}

type interactionDecisionData struct {
	ID          string                       `json:"id"`
	Label       string                       `json:"label"`
	Description string                       `json:"description"`
	Effect      a3.InteractionDecisionEffect `json:"effect"`
	Scope       a3.InteractionDecisionScope  `json:"scope"`
}

type interactionQuestionData struct {
	ID       string                     `json:"id"`
	Prompt   string                     `json:"prompt"`
	Kind     a3.InteractionQuestionKind `json:"kind"`
	Required bool                       `json:"required"`
	Options  []interactionOptionData    `json:"options"`
}

type interactionOptionData struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description"`
}

type interactionContextData struct {
	Tool    string `json:"tool"`
	Command string `json:"command"`
	Workdir string `json:"workdir"`
	Reason  string `json:"reason"`
	Detail  string `json:"detail"`
}

func interactionInputFromEvent(event a3.InteractionEvent) interactionInput {
	decisions := make([]interactionDecisionData, 0, len(event.Decisions))
	for _, decision := range event.Decisions {
		decisions = append(decisions, interactionDecisionData{
			ID: decision.ID, Label: decision.Label, Description: decision.Description,
			Effect: decision.Effect, Scope: decision.Scope,
		})
	}
	questions := make([]interactionQuestionData, 0, len(event.Questions))
	for _, question := range event.Questions {
		options := make([]interactionOptionData, 0, len(question.Options))
		for _, option := range question.Options {
			options = append(options, interactionOptionData{
				ID: option.ID, Label: option.Label, Description: option.Description,
			})
		}
		questions = append(questions, interactionQuestionData{
			ID: question.ID, Prompt: question.Prompt, Kind: question.Kind,
			Required: question.Required, Options: options,
		})
	}
	return interactionInput{
		ID: event.ID, Provider: event.Provider, Kind: event.Kind,
		Title: event.Title, Message: event.Message,
		Decisions: decisions, Questions: questions,
		Context: interactionContextData{
			Tool: event.Context.Tool, Command: event.Context.Command,
			Workdir: event.Context.Workdir, Reason: event.Context.Reason,
			Detail: event.Context.Detail,
		},
	}
}

func interactionDataFromEvent(event a3.InteractionEvent) interactionData {
	input := interactionInputFromEvent(event)
	return interactionData{
		Provider: input.Provider, Kind: input.Kind, State: event.State,
		Title: input.Title, Message: input.Message,
		Decisions: input.Decisions, Questions: input.Questions, Context: input.Context,
		Deadline: event.Deadline, Time: event.Time,
	}
}

func isBinaryApproval(event a3.InteractionEvent) bool {
	if len(event.Decisions) != 2 || len(event.Questions) != 0 {
		return false
	}
	allowOnce := 0
	deny := 0
	for _, decision := range event.Decisions {
		switch {
		case decision.Effect == a3.InteractionDecisionAllow && decision.Scope == a3.InteractionDecisionOnce:
			allowOnce++
		case decision.Effect == a3.InteractionDecisionDeny:
			deny++
		}
	}
	return allowOnce == 1 && deny == 1
}
