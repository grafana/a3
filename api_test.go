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

func TestPrimaryAPIUsesVendorNeutralInstrumentation(t *testing.T) {
	t.Parallel()

	requestType := reflect.TypeOf(a3.Request{})
	if _, ok := requestType.FieldByName("Instrumenter"); !ok {
		t.Fatal("Request does not expose Instrumenter")
	}
	if _, ok := requestType.FieldByName("O11y"); ok {
		t.Fatal("Request exposes vendor-specific O11y configuration")
	}
}

func TestPrimaryAPIUsesRefsType(t *testing.T) {
	t.Parallel()

	continuation := a3.EncodeContinuation(map[string]string{"codex": "thread-1"})
	var typed a3.Continuation = continuation

	request := a3.Request{Continuation: typed}
	if request.Continuation != continuation {
		t.Fatalf("Continuation = %q, want %q", request.Continuation, continuation)
	}
}

func TestPrimaryAPIUsesSupportType(t *testing.T) {
	t.Parallel()

	var support a3.Support
	event := a3.ConversationEvent{Supports: support}
	if event.Supports != support {
		t.Fatalf("Supports = %#v, want %#v", event.Supports, support)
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
		case a3.TextEvent:
			fmt.Print(event.Delta)
		case a3.ConversationEvent:
			_, _, _, _ = event.PID, event.PGID, event.State, event.Supports
		}
	}
	return nil
}
