// Test overview:
//
// System under test: the primary github.com/grafana/a3 package API.
// These tests lock the concise constructor, cleanup, provider, one-shot, and
// streaming surface so callers do not need the implementation package path.

package a3_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/grafana/a3"
)

func TestPrimaryAPIUsesRootPackageAndShortNames(t *testing.T) {
	t.Parallel()

	client := a3.New()
	if client == nil {
		t.Fatal("New returned nil")
	}
	if a3.Codex != a3.Provider("codex") {
		t.Fatalf("Codex = %q, want codex", a3.Codex)
	}
	if err := client.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := client.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if _, err := client.Start(t.Context(), a3.Request{Provider: a3.TestEcho}); !errors.Is(err, a3.ErrClientClosed) {
		t.Fatalf("Start after Close error = %v, want ErrClientClosed", err)
	}
}

func TestPrimaryAPIDoesNotExposeQueueOperations(t *testing.T) {
	t.Parallel()

	clientType := reflect.TypeOf(a3.New())
	if _, ok := clientType.MethodByName("Enqueue"); ok {
		t.Fatal("Client exposes Enqueue; use Start")
	}
	if _, ok := clientType.MethodByName("EnqueueCommand"); ok {
		t.Fatal("Client exposes EnqueueCommand; use StartCommand")
	}
}

func TestPrimaryAPIDoesNotExposeVendorSpecificInstrumentation(t *testing.T) {
	t.Parallel()

	requestType := reflect.TypeOf(a3.Request{})
	if _, ok := requestType.FieldByName("O11y"); ok {
		t.Fatal("Request exposes vendor-specific O11y configuration")
	}
}

func TestPrimaryAPIUsesContinuationType(t *testing.T) {
	t.Parallel()

	continuation := a3.Continuation("thread-1")
	var typed a3.Continuation = continuation

	request := a3.Request{Continuation: typed}
	if request.Continuation != continuation {
		t.Fatalf("Continuation = %q, want %q", request.Continuation, continuation)
	}
}

func TestPrimaryAPIUsesSupportType(t *testing.T) {
	t.Parallel()

	var support a3.Capabilities
	event := a3.ConversationEvent{Capabilities: support}
	if event.Capabilities != support {
		t.Fatalf("Capabilities = %#v, want %#v", event.Capabilities, support)
	}
}

func TestPrimaryAPIExposesInteractionContract(t *testing.T) {
	t.Parallel()

	handler := a3.InteractionHandler(func(context.Context, a3.InteractionEvent) (a3.InteractionResponse, error) {
		return a3.InteractionResponse{ChoiceIDs: []string{"allow"}}, nil
	})
	client := a3.New(a3.WithInteractionHandler(handler))
	defer client.Close()

	req := a3.Request{InteractionHandler: handler, PermissionAutoreply: a3.PermissionAutoreplyApprove}
	event := a3.InteractionEvent{
		ID: "permission-1", ThreadID: "child-1", Kind: a3.InteractionKindPermission,
		Status: a3.StatusRunning, Title: "Run command", Prompt: "Run go test?",
		Choices: []a3.InteractionChoice{{ID: "allow", Label: "Allow", PermissionEffect: a3.PermissionEffectAllowOnce}},
	}
	if req.InteractionHandler == nil || req.PermissionAutoreply != a3.PermissionAutoreplyApprove || event.Choices[0].PermissionEffect != a3.PermissionEffectAllowOnce {
		t.Fatalf("interaction API = %#v", event)
	}

	for _, target := range []struct {
		value error
		want  error
	}{
		{value: &a3.InteractionUnknownError{ID: "missing"}, want: a3.ErrInteractionUnknown},
		{value: &a3.InteractionCompletedError{ID: "done"}, want: a3.ErrInteractionCompleted},
		{value: &a3.InteractionInvalidError{ID: "bad"}, want: a3.ErrInteractionInvalid},
		{value: &a3.InteractionTransportError{ID: "broken"}, want: a3.ErrInteractionTransport},
		{value: &a3.PermissionAutoreplyUnsupportedError{Provider: a3.Pi}, want: a3.ErrPermissionAutoreplyUnsupported},
		{value: &a3.PermissionAutoreplyUnresolvableError{Provider: a3.Codex, InteractionID: "ambiguous"}, want: a3.ErrPermissionAutoreplyUnresolvable},
	} {
		if !errors.Is(target.value, target.want) {
			t.Fatalf("errors.Is(%T, %v) = false", target.value, target.want)
		}
	}
}

// primaryAPIExample is deliberately compile-only. It mirrors the documented
// one-shot and streaming API without starting a real coding-agent process.
func primaryAPIExample(ctx context.Context, prompt string) error {
	client := a3.New()
	defer client.Close()

	result, err := client.Ask(ctx, a3.Request{
		Provider: a3.Codex,
		Prompt:   "Summarise this repository.",
	})
	if err != nil {
		return err
	}
	_ = result

	process, err := client.Start(ctx, a3.Request{
		Provider: a3.Codex,
		Prompt:   prompt,
	})
	if err != nil {
		return err
	}

	for event := range process.Stream(ctx) {
		switch event := event.(type) {
		case a3.ContinuationEvent:
			_ = event.Continuation
		case a3.TextEvent:
			fmt.Print(event.Delta)
		case a3.ConversationEvent:
			_, _, _, _ = event.PID, event.PGID, event.State, event.Capabilities
		}
	}
	return nil
}
