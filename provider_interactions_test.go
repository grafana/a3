package a3

import (
	"context"
	"reflect"
	"testing"

	providerclaude "github.com/grafana/a3/internal/providers/claude"
	providercodex "github.com/grafana/a3/internal/providers/codex"
	providerpi "github.com/grafana/a3/internal/providers/pi"
	providertestecho "github.com/grafana/a3/internal/providers/testecho"
)

func TestProviderInteractionBridgesPreserveContractAndResponse(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		bridge func(func([]string, string, bool)) providerInteraction
	}{
		{
			name: "claude",
			bridge: func(record func([]string, string, bool)) providerInteraction {
				return claudeProviderInteraction(providerclaude.Interaction{
					ID: "prompt-1", ThreadID: "child-1", Kind: "permission", Title: "Title", Prompt: "Prompt",
					Choices: []providerclaude.Choice{{ID: "allow", Label: "Allow", Description: "Proceed", PermissionEffect: "allow_once"}},
					Respond: func(_ context.Context, response providerclaude.Response) error {
						record(response.ChoiceIDs, response.Text, response.Cancel)
						return nil
					},
				})
			},
		},
		{
			name: "codex",
			bridge: func(record func([]string, string, bool)) providerInteraction {
				return codexProviderInteraction(providercodex.Interaction{
					ID: "prompt-1", ThreadID: "child-1", Kind: "permission", Title: "Title", Prompt: "Prompt",
					Choices: []providercodex.Choice{{ID: "allow", Label: "Allow", Description: "Proceed", PermissionEffect: "allow_once"}},
					Respond: func(_ context.Context, response providercodex.Response) error {
						record(response.ChoiceIDs, response.Text, response.Cancel)
						return nil
					},
				})
			},
		},
		{
			name: "pi",
			bridge: func(record func([]string, string, bool)) providerInteraction {
				return piProviderInteraction(providerpi.Interaction{
					ID: "prompt-1", ThreadID: "child-1", Kind: "selection", Title: "Title", Prompt: "Prompt",
					Choices: []providerpi.Choice{{ID: "allow", Label: "Allow", Description: "Proceed"}},
					Respond: func(_ context.Context, response providerpi.Response) error {
						record(response.ChoiceIDs, response.Text, response.Cancel)
						return nil
					},
				})
			},
		},
		{
			name: "testecho",
			bridge: func(record func([]string, string, bool)) providerInteraction {
				return testEchoProviderInteraction(providertestecho.Interaction{
					ID: "prompt-1", ThreadID: "child-1", Kind: "permission", Title: "Title", Prompt: "Prompt",
					Choices: []providertestecho.Choice{{ID: "allow", Label: "Allow", Description: "Proceed", PermissionEffect: "allow_once"}},
					Respond: func(_ context.Context, response providertestecho.Response) error {
						record(response.ChoiceIDs, response.Text, response.Cancel)
						return nil
					},
				})
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			var gotChoiceIDs []string
			var gotText string
			var gotCancel bool
			interaction := test.bridge(func(choiceIDs []string, text string, cancel bool) {
				gotChoiceIDs = append([]string(nil), choiceIDs...)
				gotText = text
				gotCancel = cancel
			})
			wantEvent := InteractionEvent{
				ID: "prompt-1", ThreadID: "child-1", Kind: InteractionKindPermission,
				Title: "Title", Prompt: "Prompt",
				Choices: []InteractionChoice{{ID: "allow", Label: "Allow", Description: "Proceed", PermissionEffect: PermissionEffectAllowOnce}},
			}
			if test.name == "pi" {
				wantEvent.Kind = InteractionKindSelection
				wantEvent.Choices[0].PermissionEffect = ""
			}
			if !reflect.DeepEqual(interaction.Event, wantEvent) {
				t.Fatalf("event = %#v, want %#v", interaction.Event, wantEvent)
			}
			if err := interaction.Reply(context.Background(), InteractionResponse{ChoiceIDs: []string{"allow"}, Text: "answer"}); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(gotChoiceIDs, []string{"allow"}) || gotText != "answer" || gotCancel {
				t.Fatalf("provider response = %#v %q %v", gotChoiceIDs, gotText, gotCancel)
			}
		})
	}
}

func TestNativeInteractionCapabilities(t *testing.T) {
	t.Parallel()

	for _, provider := range []Provider{Claude, Codex, Pi, TestEcho, Gemini, Cursor, Qwen, Opencode} {
		if !processCapabilities(provider, true).Interactions {
			t.Errorf("%s interactions = false", provider)
		}
	}
	if processCapabilities(Codex, false).Interactions {
		t.Fatal("exact command interactions = true")
	}
	for _, provider := range []Provider{Claude, Codex, TestEcho, Gemini, Cursor, Qwen, Opencode} {
		if !processCapabilities(provider, true).PermissionInteractions {
			t.Errorf("%s permission interactions = false", provider)
		}
	}
	if processCapabilities(Pi, true).PermissionInteractions {
		t.Fatal("pi permission interactions = true")
	}
}

func TestInteractionEventDropsPermissionEffectsFromNonPermissionChoices(t *testing.T) {
	event := interactionEvent("selection-1", "", "selection", "", "", []InteractionChoice{{
		ID: "yes", PermissionEffect: PermissionEffectAllowOnce,
	}}, false, false, false)
	if got := event.Choices[0].PermissionEffect; got != "" {
		t.Fatalf("selection permission effect = %q, want empty", got)
	}
}

func TestProviderInteractionBridgesPreserveCancellation(t *testing.T) {
	canceled := make(chan struct{})
	tests := []struct {
		name        string
		interaction providerInteraction
	}{
		{"claude", claudeProviderInteraction(providerclaude.Interaction{Canceled: canceled})},
		{"codex", codexProviderInteraction(providercodex.Interaction{Canceled: canceled})},
		{"pi", piProviderInteraction(providerpi.Interaction{Canceled: canceled})},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if test.interaction.Canceled != canceled {
				t.Fatal("cancellation channel was not preserved")
			}
		})
	}
}
