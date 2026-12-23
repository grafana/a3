package opencode

// Grafana-local patch tests; not in upstream github.com/grafana/a3.

import (
	"bufio"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/grafana/a3/internal/providers"
)

// observeFixture feeds the recorded server events to a follow of ses_root.
// The events have the shapes of OpenCode 1.x: a part's text arrives as
// message.part.delta events and again whole in message.part.updated.
func observeFixture(t *testing.T) providers.StreamEvent {
	t.Helper()
	file, err := os.Open("testdata/children-events.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	children := NewChildren("ses_root")
	var all providers.StreamEvent
	lines := bufio.NewScanner(file)
	for lines.Scan() {
		event := children.Observe(lines.Bytes())
		all.Threads = append(all.Threads, event.Threads...)
		all.Text = append(all.Text, event.Text...)
		all.Activities = append(all.Activities, event.Activities...)
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	return all
}

func TestChildrenReportsTheChildSessionsOfTheRootAsThreads(t *testing.T) {
	all := observeFixture(t)

	wantThreads := []providers.Thread{
		{ID: "ses_child", Status: "running", Title: "Read a.txt (@general subagent)"},
		{ID: "ses_child", Status: "running", Prompt: "Read a.txt and report its first word."},
		{ID: "ses_nested", ParentID: "ses_child", Status: "running", Title: "Nested check"},
		{ID: "ses_nested", ParentID: "ses_child", Status: "completed"},
		{ID: "ses_child", Status: "completed"},
		{ID: "ses_child", Status: "completed", Title: "Read a.txt (@general subagent)"},
	}
	if !reflect.DeepEqual(all.Threads, wantThreads) {
		t.Fatalf("threads = %+v\nwant %+v", all.Threads, wantThreads)
	}

	var text strings.Builder
	for _, fragment := range all.Text {
		if fragment.ThreadID != "ses_child" || fragment.ID != "opencode:prt_text" {
			t.Fatalf("text fragment %+v is not the child's reply", fragment)
		}
		text.WriteString(fragment.Delta)
	}
	if text.String() != "The first word is hello." {
		t.Fatalf("child text = %q: the deltas and the whole part must add up to the part once, without the reasoning", text.String())
	}

	var work []string
	for _, activity := range all.Activities {
		if activity.ThreadID != "ses_child" || activity.ID != "opencode:ses_child:call_1" {
			t.Fatalf("activity %+v is not the child's call", activity)
		}
		work = append(work, activity.Status+" "+activity.Label+" "+activity.Detail)
	}
	want := []string{`running /work/a.txt {"filePath":"/work/a.txt"}`, "completed /work/a.txt hello is the first word"}
	if !reflect.DeepEqual(work, want) {
		t.Fatalf("child work = %q, want %q", work, want)
	}
}

func TestChildrenEndsAnAbortedChildAsStoppedAndAFailedOneAsFailed(t *testing.T) {
	children := NewChildren("ses_root")
	for _, line := range []string{
		`{"type":"session.created","properties":{"info":{"id":"ses_a","parentID":"ses_root"}}}`,
		`{"type":"session.created","properties":{"info":{"id":"ses_b","parentID":"ses_root"}}}`,
	} {
		children.Observe([]byte(line))
	}
	stopped := children.Observe([]byte(`{"type":"session.error","properties":{"sessionID":"ses_a","error":{"name":"MessageAbortedError"}}}`))
	failed := children.Observe([]byte(`{"type":"session.error","properties":{"sessionID":"ses_b","error":{"name":"ProviderAuthError"}}}`))
	if got := stopped.Threads; len(got) != 1 || got[0].Status != "stopped" {
		t.Fatalf("aborted child = %+v, want stopped", got)
	}
	if got := failed.Threads; len(got) != 1 || got[0].Status != "failed" {
		t.Fatalf("failed child = %+v, want failed", got)
	}
	again := children.Observe([]byte(`{"type":"session.status","properties":{"sessionID":"ses_b","status":{"type":"busy"}}}`))
	if got := again.Threads; len(got) != 1 || got[0].Status != "running" {
		t.Fatalf("a child that a later call prompts again = %+v, want running", got)
	}
	if event := children.Observe([]byte(`not json`)); !reflect.DeepEqual(event, providers.StreamEvent{}) {
		t.Fatalf("a line that is not an event = %+v, want nothing", event)
	}
}
