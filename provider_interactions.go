package a3

import (
	"context"

	provideracp "github.com/grafana/a3/internal/providers/acp"
	providerclaude "github.com/grafana/a3/internal/providers/claude"
	providercodex "github.com/grafana/a3/internal/providers/codex"
	providerpi "github.com/grafana/a3/internal/providers/pi"
	providertestecho "github.com/grafana/a3/internal/providers/testecho"
)

func acpProviderInteraction(event provideracp.Interaction) providerInteraction {
	public := interactionEvent(event.ID, event.ThreadID, event.Kind, event.Title, event.Prompt, acpInteractionChoices(event.Choices), event.AllowText, event.Multiple, event.Secret)

	public.Questions = interactionQuestions(event.Questions)
	return providerInteraction{
		Event:    public,
		Canceled: event.Canceled,
		Reply: func(ctx context.Context, response InteractionResponse) error {
			return event.Respond(ctx, provideracp.Response{
				ChoiceIDs: append([]string(nil), response.ChoiceIDs...), Text: response.Text, Cancel: response.Cancel,
				Answers: providerAnswers(response.Answers),
			})
		},
	}
}

func claudeProviderInteraction(event providerclaude.Interaction) providerInteraction {
	public := interactionEvent(event.ID, event.ThreadID, event.Kind, event.Title, event.Prompt, claudeInteractionChoices(event.Choices), event.AllowText, event.Multiple, event.Secret)

	public.Questions = interactionQuestions(event.Questions)
	public.Plan = event.Plan
	public.Command = event.Command
	public.Feedback = event.Feedback
	return providerInteraction{
		Event:    public,
		Canceled: event.Canceled,
		Reply: func(ctx context.Context, response InteractionResponse) error {
			return event.Respond(ctx, providerclaude.Response{
				ChoiceIDs: append([]string(nil), response.ChoiceIDs...), Text: response.Text, Cancel: response.Cancel,
				Answers: providerAnswers(response.Answers), Feedback: response.Feedback,
			})
		},
	}
}

func codexProviderInteraction(event providercodex.Interaction) providerInteraction {
	public := interactionEvent(event.ID, event.ThreadID, event.Kind, event.Title, event.Prompt, codexInteractionChoices(event.Choices), event.AllowText, event.Multiple, event.Secret)

	public.Questions = interactionQuestions(event.Questions)
	return providerInteraction{
		Event:    public,
		Canceled: event.Canceled,
		Reply: func(ctx context.Context, response InteractionResponse) error {
			return event.Respond(ctx, providercodex.Response{
				ChoiceIDs: append([]string(nil), response.ChoiceIDs...), Text: response.Text, Cancel: response.Cancel,
				Answers: providerAnswers(response.Answers),
			})
		},
	}
}

func piProviderInteraction(event providerpi.Interaction) providerInteraction {
	return providerInteraction{
		Event:    interactionEvent(event.ID, event.ThreadID, event.Kind, event.Title, event.Prompt, piInteractionChoices(event.Choices), event.AllowText, event.Multiple, event.Secret),
		Canceled: event.Canceled,
		Reply: func(ctx context.Context, response InteractionResponse) error {
			return event.Respond(ctx, providerpi.Response{
				ChoiceIDs: append([]string(nil), response.ChoiceIDs...), Text: response.Text, Cancel: response.Cancel,
			})
		},
	}
}

func testEchoProviderInteraction(event providertestecho.Interaction) providerInteraction {
	return providerInteraction{
		Event: interactionEvent(event.ID, event.ThreadID, event.Kind, event.Title, event.Prompt, testEchoInteractionChoices(event.Choices), event.AllowText, event.Multiple, event.Secret),
		Reply: func(ctx context.Context, response InteractionResponse) error {
			return event.Respond(ctx, providertestecho.Response{
				ChoiceIDs: append([]string(nil), response.ChoiceIDs...), Text: response.Text, Cancel: response.Cancel,
			})
		},
	}
}

func interactionEvent(id, threadID, kind, title, prompt string, choices []InteractionChoice, allowText, multiple, secret bool) InteractionEvent {
	if InteractionKind(kind) != InteractionKindPermission {
		for i := range choices {
			choices[i].PermissionEffect = ""
		}
	}
	return InteractionEvent{
		ID: id, ThreadID: threadID, Kind: InteractionKind(kind), Title: title, Prompt: prompt,
		Choices: choices, AllowText: allowText, Multiple: multiple, Secret: secret,
	}
}

func acpInteractionChoices(choices []provideracp.Choice) []InteractionChoice {
	result := make([]InteractionChoice, len(choices))
	for i, choice := range choices {
		result[i] = InteractionChoice{ID: choice.ID, Label: choice.Label, Description: choice.Description, PermissionEffect: PermissionEffect(choice.PermissionEffect)}
	}
	return result
}

func claudeInteractionChoices(choices []providerclaude.Choice) []InteractionChoice {
	result := make([]InteractionChoice, len(choices))
	for i, choice := range choices {
		result[i] = InteractionChoice{ID: choice.ID, Label: choice.Label, Description: choice.Description, PermissionEffect: PermissionEffect(choice.PermissionEffect)}
	}
	return result
}

func codexInteractionChoices(choices []providercodex.Choice) []InteractionChoice {
	result := make([]InteractionChoice, len(choices))
	for i, choice := range choices {
		result[i] = InteractionChoice{ID: choice.ID, Label: choice.Label, Description: choice.Description, PermissionEffect: PermissionEffect(choice.PermissionEffect)}
	}
	return result
}

func piInteractionChoices(choices []providerpi.Choice) []InteractionChoice {
	result := make([]InteractionChoice, len(choices))
	for i, choice := range choices {
		result[i] = InteractionChoice{ID: choice.ID, Label: choice.Label, Description: choice.Description}
	}
	return result
}

func testEchoInteractionChoices(choices []providertestecho.Choice) []InteractionChoice {
	result := make([]InteractionChoice, len(choices))
	for i, choice := range choices {
		result[i] = InteractionChoice{ID: choice.ID, Label: choice.Label, Description: choice.Description, PermissionEffect: PermissionEffect(choice.PermissionEffect)}
	}
	return result
}
