// Test overview:
//
// System under test: ACP permission request mapping.
// These tests exercise choice mapping, reply validation, single settlement,
// cancellation, and fail-closed handling when nobody owns the prompt.
// The suite protects every ACP provider from interaction regressions.

package acp

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
)

func TestPermissionRequestBecomesAnInteraction(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	interactions := make(chan Interaction, 1)
	runtime := NewRuntime(stdin, Config{Agent: "opencode", Prompt: "first"}, Callbacks{
		Interaction: func(interaction Interaction) { interactions <- interaction },
	})
	startSession(t, runtime, stdin)

	runtime.HandleLine(`{"jsonrpc":"2.0","id":0,"method":"session/request_permission","params":{"sessionId":"ses_1","toolCall":{"toolCallId":"call_1","title":"echo hello","kind":"execute","rawInput":{"command":"echo hello"}},"options":[{"optionId":"once","kind":"allow_once","name":"Allow once"},{"optionId":"always","kind":"allow_always","name":"Always allow"},{"optionId":"reject","kind":"reject_once","name":"Reject"},{"optionId":"never","kind":"reject_always","name":"Never allow"}]}}`)

	interaction := <-interactions
	if interaction.ID != "call_1" || interaction.Kind != "permission" {
		t.Fatalf("interaction = %#v, want call_1 permission", interaction)
	}
	if interaction.Title != "Approve command" || interaction.Prompt != "echo hello" {
		t.Fatalf("title = %q prompt = %q", interaction.Title, interaction.Prompt)
	}
	wantChoices := []Choice{
		{ID: "once", Label: "Allow once", PermissionEffect: "allow_once"},
		{ID: "always", Label: "Always allow", PermissionEffect: "allow_always"},
		{ID: "reject", Label: "Reject", PermissionEffect: "deny_once"},
		{ID: "never", Label: "Never allow", PermissionEffect: "deny_always"},
	}
	if !reflect.DeepEqual(interaction.Choices, wantChoices) {
		t.Fatalf("choices = %#v, want %#v", interaction.Choices, wantChoices)
	}
	if interaction.AllowText || interaction.Multiple || interaction.Secret {
		t.Fatalf("interaction = %#v, want a choice-only prompt", interaction)
	}

	if err := interaction.Respond(context.Background(), Response{ChoiceIDs: []string{"once"}}); err != nil {
		t.Fatal(err)
	}
	assertResult(t, stdin.line(3), 0, map[string]any{
		"outcome": map[string]any{"outcome": "selected", "optionId": "once"},
	})
}

func TestPermissionTitlesFollowTheToolCallKind(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		kind string
		want string
	}{
		{kind: "execute", want: "Approve command"},
		{kind: "edit", want: "Approve file change"},
		{kind: "delete", want: "Approve file change"},
		{kind: "move", want: "Approve file change"},
		{kind: "fetch", want: "Approve web request"},
		{kind: "read", want: "Approve tool call"},
		{kind: "", want: "Approve tool call"},
	} {
		t.Run(test.kind, func(t *testing.T) {
			t.Parallel()
			if got := approvalTitle(test.kind); got != test.want {
				t.Fatalf("approvalTitle(%q) = %q, want %q", test.kind, got, test.want)
			}
		})
	}
}

func TestPermissionGeneratesAnIDAndFallsBackToRawInput(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	interactions := make(chan Interaction, 1)
	runtime := NewRuntime(stdin, Config{Agent: "gemini", Prompt: "first"}, Callbacks{
		Interaction: func(interaction Interaction) { interactions <- interaction },
	})
	startSession(t, runtime, stdin)

	runtime.HandleLine(`{"jsonrpc":"2.0","id":12,"method":"session/request_permission","params":{"sessionId":"ses_1","toolCall":{"kind":"edit","rawInput":{"file_path":"/repo/main.go"}},"options":[{"optionId":"allow","kind":"allow_once","name":"Allow"}]}}`)

	interaction := <-interactions
	if interaction.ID != "acp-permission-1" {
		t.Fatalf("ID = %q, want a generated interaction id", interaction.ID)
	}
	if interaction.Prompt != "/repo/main.go" {
		t.Fatalf("prompt = %q, want the raw input path", interaction.Prompt)
	}
}

func TestPermissionCancellationSendsTheCancelledOutcome(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	interactions := make(chan Interaction, 1)
	runtime := NewRuntime(stdin, Config{Agent: "gemini", Prompt: "first"}, Callbacks{
		Interaction: func(interaction Interaction) { interactions <- interaction },
	})
	startSession(t, runtime, stdin)
	runtime.HandleLine(`{"jsonrpc":"2.0","id":4,"method":"session/request_permission","params":{"sessionId":"ses_1","toolCall":{"toolCallId":"call_1","title":"rm -rf /","kind":"execute"},"options":[{"optionId":"allow","kind":"allow_once","name":"Allow"}]}}`)
	interaction := <-interactions

	if err := interaction.Respond(context.Background(), Response{Cancel: true}); err != nil {
		t.Fatal(err)
	}
	assertResult(t, stdin.line(3), 4, map[string]any{
		"outcome": map[string]any{"outcome": "cancelled"},
	})
}

func TestPermissionRepliesSettleExactlyOnce(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	interaction := pendingPermission(t, stdin)

	if err := interaction.Respond(context.Background(), Response{ChoiceIDs: []string{"allow"}}); err != nil {
		t.Fatal(err)
	}
	err := interaction.Respond(context.Background(), Response{ChoiceIDs: []string{"allow"}})
	if !errors.Is(err, ErrInteractionResponded) {
		t.Fatalf("second reply error = %v, want ErrInteractionResponded", err)
	}
}

func TestInvalidPermissionRepliesAreRejectedWithoutWriting(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name     string
		response Response
	}{
		{name: "text", response: Response{Text: "maybe"}},
		{name: "unknown choice", response: Response{ChoiceIDs: []string{"nope"}}},
		{name: "multiple choices", response: Response{ChoiceIDs: []string{"allow", "deny"}}},
		{name: "no choice", response: Response{}},
		{name: "cancel with a choice", response: Response{Cancel: true, ChoiceIDs: []string{"allow"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			stdin := &recordingWriteCloser{}
			interaction := pendingPermission(t, stdin)

			err := interaction.Respond(context.Background(), test.response)
			if !errors.Is(err, ErrInvalidInteractionResponse) {
				t.Fatalf("error = %v, want ErrInvalidInteractionResponse", err)
			}
			if got := stdin.lineNow(3); got != "" {
				t.Fatalf("unexpected provider write: %s", got)
			}
			// The prompt stays valid so the caller can retry.
			if err := interaction.Respond(context.Background(), Response{ChoiceIDs: []string{"allow"}}); err != nil {
				t.Fatalf("retry after an invalid reply: %v", err)
			}
		})
	}
}

func TestUnownedPermissionIsCancelledImmediately(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	runtime := NewRuntime(stdin, Config{Agent: "gemini", Prompt: "first"}, Callbacks{})
	startSession(t, runtime, stdin)

	runtime.HandleLine(`{"jsonrpc":"2.0","id":5,"method":"session/request_permission","params":{"sessionId":"ses_1","toolCall":{"toolCallId":"call_1","title":"bash","kind":"execute"},"options":[{"optionId":"allow","kind":"allow_once","name":"Allow"}]}}`)
	assertResult(t, stdin.line(3), 5, map[string]any{
		"outcome": map[string]any{"outcome": "cancelled"},
	})
}

func TestSettlementCancelsPendingPermissions(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	interaction := pendingPermission(t, stdin)

	if err := interaction.Runtime.Stop(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-interaction.Canceled:
	default:
		t.Fatal("Canceled remains open after the run settled")
	}
	if err := interaction.Respond(context.Background(), Response{ChoiceIDs: []string{"allow"}}); !errors.Is(err, ErrInteractionResponded) {
		t.Fatalf("reply after settlement = %v, want ErrInteractionResponded", err)
	}
}

func TestPermissionWithoutOptionsFailsTheRun(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	failures := make(chan error, 1)
	runtime := NewRuntime(stdin, Config{Agent: "gemini", Prompt: "first"}, Callbacks{
		Interaction: func(Interaction) { t.Error("interaction published without options") },
		Error:       func(err error) { failures <- err },
	})
	startSession(t, runtime, stdin)

	runtime.HandleLine(`{"jsonrpc":"2.0","id":6,"method":"session/request_permission","params":{"sessionId":"ses_1","toolCall":{"toolCallId":"call_1"},"options":[]}}`)
	if err := <-failures; err == nil {
		t.Fatal("missing options did not fail the run")
	}
}

// pendingPermission returns one running interaction with a single allow choice.
func pendingPermission(t *testing.T, stdin *recordingWriteCloser) pendingInteraction {
	t.Helper()
	interactions := make(chan Interaction, 1)
	runtime := NewRuntime(stdin, Config{Agent: "gemini", Prompt: "first"}, Callbacks{
		Interaction: func(interaction Interaction) { interactions <- interaction },
	})
	startSession(t, runtime, stdin)
	runtime.HandleLine(`{"jsonrpc":"2.0","id":9,"method":"session/request_permission","params":{"sessionId":"ses_1","toolCall":{"toolCallId":"call_1","title":"bash","kind":"execute"},"options":[{"optionId":"allow","kind":"allow_once","name":"Allow"},{"optionId":"deny","kind":"reject_once","name":"Deny"}]}}`)
	return pendingInteraction{Interaction: <-interactions, Runtime: runtime}
}

type pendingInteraction struct {
	Interaction
	Runtime *Runtime
}

func assertResult(t *testing.T, line string, id int, result map[string]any) {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal([]byte(line), &got); err != nil {
		t.Fatalf("decode %q: %v", line, err)
	}
	want := map[string]any{"jsonrpc": "2.0", "id": float64(id), "result": result}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("result = %#v, want %#v", got, want)
	}
}
