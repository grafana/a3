// Test overview:
//
// System under test: Codex provider command builder.
// These tests exercise app-server transport selection and native extra arguments.
// The suite protects provider-specific CLI arguments from regressions.

package codex

import (
	"bytes"
	"reflect"
	"testing"

	"github.com/grafana/a3/internal/providers"
)

func TestBuildAddsAppServerAndNativeArgs(t *testing.T) {
	t.Parallel()

	req := providers.Request{
		CommandPath:  "codex",
		Prompt:       "hello",
		Continuation: "def",
		ExtraArgs:    []string{"-c", `model="gpt-5.5"`, "--enable", "feature"},
	}
	spec, err := Build(req)
	if err != nil {
		t.Fatal(err)
	}

	wantArgs := []string{"app-server", "--stdio", "-c", `model="gpt-5.5"`, "--enable", "feature"}
	if spec.Path != "codex" || !reflect.DeepEqual(spec.Args, wantArgs) {
		t.Fatalf("got %q %#v, want codex %#v", spec.Path, spec.Args, wantArgs)
	}
}

func TestRuntimeReportsNativeThreadID(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	var got string
	runtime := NewRuntime(&stdin, RuntimeConfig{Prompt: "hello"}, RuntimeCallbacks{
		Continuation: func(id string) error {
			got = id
			return nil
		},
	})
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	runtime.HandleLine(`{"id":1,"result":{}}`)
	runtime.HandleLine(`{"id":2,"result":{"thread":{"id":"thread-1"}}}`)
	if got != "thread-1" {
		t.Fatalf("continuation = %q, want thread-1", got)
	}
}

func TestParseOwnsCodexAppServerEvents(t *testing.T) {
	t.Parallel()

	event := Parse(`{"method":"thread/started","params":{"thread":{"id":"thread-1"}}}`)
	if !event.Recognized || event.Continuation != "thread-1" {
		t.Fatalf("thread event = %#v", event)
	}
	event = Parse(`{"method":"item/agentMessage/delta","params":{"itemId":"message-1","delta":"hello"}}`)
	wantText := []providers.TextFragment{{ID: "message-1", Delta: "hello"}}
	if !reflect.DeepEqual(event.Text, wantText) {
		t.Fatalf("text = %#v, want %#v", event.Text, wantText)
	}
}
