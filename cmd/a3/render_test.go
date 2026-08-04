// Test overview:
//
// System under test: the provider-neutral CLI stream renderer.
// These tests protect ordered text/activity rendering and raw passthrough.

package main

import (
	"bytes"
	"testing"

	"github.com/grafana/a3/pkg/a3"
)

func TestRendererShowsNormalizedTextAndActivity(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	renderer := newStreamRenderer(&buf, false, false)
	renderer.Stream(a3.TextEvent{ID: "agent", Delta: "hello", Text: "hello"})
	renderer.Stream(a3.ActivityEvent{
		ID: "command-1", Kind: a3.ActivityKindCommand, Status: a3.ActivityStatusRunning,
		Label: "go test ./...", Detail: "/workspace", TextOffset: 5,
	})
	renderer.Stream(a3.ActivityEvent{
		ID: "command-1", Kind: a3.ActivityKindCommand, Status: a3.ActivityStatusCompleted,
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
	for _, event := range []a3.ProcessEvent{
		{ID: "a3-process-example", Provider: a3.ProviderCodex, State: a3.ProcessStateQueued, ExitCode: -1},
		{ID: "a3-process-example", Provider: a3.ProviderCodex, State: a3.ProcessStateRunning, PID: 43122, PGID: 43122, ExitCode: -1},
		{ID: "a3-process-example", Provider: a3.ProviderCodex, State: a3.ProcessStateCompleted, PID: 43122, PGID: 43122, ExitCode: 0},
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
	renderer.Stream(a3.ActivityEvent{Kind: a3.ActivityKindTool, Status: a3.ActivityStatusFailed, Label: "tool"})
	if err := renderer.Close(); err != nil {
		t.Fatal(err)
	}
	want := ansiDim + "> " + ansiReset + "do a thing\n" + ansiRed + "[tool failed] tool" + ansiReset + "\n"
	if got := buf.String(); got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}
