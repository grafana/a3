// Test overview:
//
// System under test: the provider-neutral CLI stream renderer.
// These tests protect ordered text/activity rendering and raw passthrough.

package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/grafana/a3"
)

func TestRendererShowsNormalizedTextAndActivity(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	renderer := newStreamRenderer(&buf, false, false)
	renderer.Stream(a3.TextEvent{ID: "agent", Delta: "hello", Text: "hello"})
	renderer.Stream(a3.ActivityEvent{
		ID: "command-1", Kind: a3.ActivityKindCommand, Status: a3.StatusRunning,
		Label: "go test ./...", Detail: "/workspace", TextOffset: 5,
	})
	renderer.Stream(a3.ActivityEvent{
		ID: "command-1", Kind: a3.ActivityKindCommand, Status: a3.StatusCompleted,
		Label: "go test ./...", Detail: "/workspace", TextOffset: 5,
	})
	if err := renderer.Close(); err != nil {
		t.Fatal(err)
	}
	want := "hello\n[command running] go test ./... (/workspace)\n[command completed] go test ./... (/workspace)\n"
	if got := buf.String(); got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}

func TestRendererShowsChildThreadLifecycleAndAttributedOutput(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	renderer := newStreamRenderer(&buf, false, false)
	renderer.Stream(a3.ThreadEvent{ID: "child-1", Status: a3.StatusRunning})
	renderer.Stream(a3.TextEvent{ID: "message-1", ThreadID: "child-1", Delta: "hello from child"})
	renderer.Stream(a3.ActivityEvent{
		ID: "tool-1", ThreadID: "child-1", Kind: a3.ActivityKindTool,
		Status: a3.StatusRunning, Label: "inspect",
	})
	renderer.Stream(a3.ThreadEvent{ID: "child-1", Status: a3.StatusCompleted})
	if err := renderer.Close(); err != nil {
		t.Fatal(err)
	}
	want := "[thread running] child-1\n[thread child-1]\nhello from child\n[tool running] inspect [thread child-1]\n[thread completed] child-1\n"
	if got := buf.String(); got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}

func TestRendererShowsRunningInteractionWithoutResponseMaterial(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	renderer := newStreamRenderer(&buf, false, false)
	renderer.Stream(a3.InteractionEvent{
		ID: "permission-1", Kind: a3.InteractionKind("permission"), Status: a3.StatusRunning,
		Title: "Run command", Prompt: "Allow go test?", Secret: true,
		Choices: []a3.InteractionChoice{
			{ID: "allow", Label: "Allow", Description: "Run once"},
			{ID: "deny", Label: "Deny"},
		},
	})
	if err := renderer.Close(); err != nil {
		t.Fatal(err)
	}
	want := "[permission running] Run command\nAllow go test?\n  1) Allow — Run once [allow]\n  2) Deny [deny]\nReply with a choice number or ID; /cancel cancels.\n"
	if got := buf.String(); got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}

func TestRendererRawLinePassesProviderOutputThrough(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	renderer := newStreamRenderer(&buf, true, false)
	renderer.Prompt("hidden")
	renderer.Line(a3.Event{Type: a3.EventStdout, Data: `{"provider":"record"}`})
	if err := renderer.Close(); err != nil {
		t.Fatal(err)
	}
	if got, want := buf.String(), "{\"provider\":\"record\"}\n"; got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}

func TestRendererDoesNotPrintProcessLifecycleEvents(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	renderer := newStreamRenderer(&buf, false, false)
	for _, event := range []a3.ConversationEvent{
		{ID: "a3-conversation-example", Provider: a3.Codex, State: a3.ConversationStateRunning, PID: 43122, PGID: 43122, ExitCode: -1},
		{ID: "a3-conversation-example", Provider: a3.Codex, State: a3.ConversationStateCompleted, PID: 43122, PGID: 43122, ExitCode: 0},
	} {
		renderer.Stream(event)
	}
	if err := renderer.Close(); err != nil {
		t.Fatal(err)
	}
	if got := buf.String(); got != "" {
		t.Fatalf("process lifecycle output = %q, want no assistant output", got)
	}
}

func TestRendererPromptAndActivityColor(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	renderer := newStreamRenderer(&buf, false, true)
	renderer.Prompt("do  a\nthing")
	renderer.Stream(a3.ActivityEvent{Kind: a3.ActivityKindTool, Status: a3.StatusFailed, Label: "tool"})
	if err := renderer.Close(); err != nil {
		t.Fatal(err)
	}
	want := ansiDim + "> " + ansiReset + "do a thing\n" + ansiRed + "[tool failed] tool" + ansiReset + "\n"
	if got := buf.String(); got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}

func TestRendererShowsAllStructuredQuestions(t *testing.T) {
	var buf bytes.Buffer
	r := newStreamRenderer(&buf, false, false)
	r.Stream(a3.InteractionEvent{ID: "q", Kind: a3.InteractionKindQuestion, Status: a3.StatusRunning, Questions: []a3.InteractionQuestion{{ID: "db", Text: "Database?", Options: []a3.QuestionOption{{Label: "Postgres"}}}, {ID: "name", Text: "Name?", AllowText: true}}})
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"Database?", "Postgres", "Name?", "db", "name", "JSON", "/cancel"} {
		if !strings.Contains(buf.String(), part) {
			t.Fatalf("missing %q in %q", part, buf.String())
		}
	}
}
