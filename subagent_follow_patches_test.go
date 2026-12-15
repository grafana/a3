package a3

// Grafana-local patch tests; not in upstream github.com/grafana/a3.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/grafana/a3/internal/providers"
)

// fakeOpenCodeEvents serves the recorded events of OpenCode's server as a
// server-sent event stream, behind its basic auth, and keeps the stream open
// until the client leaves, as the server does.
func fakeOpenCodeEvents(t *testing.T, password string) *httptest.Server {
	t.Helper()
	fixture, err := os.ReadFile("internal/providers/opencode/testdata/children-events.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, got, ok := r.BasicAuth(); !ok || user != "opencode" || got != password {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/event" || r.URL.Query().Get("directory") != "/work" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for line := range strings.Lines(string(fixture)) {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", strings.TrimSpace(line))
		}
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)
	return server
}

func followingConversation(ctx context.Context, server *httptest.Server, password string) *Conversation {
	return &Conversation{
		req: Request{Provider: Opencode, FollowSubagents: true, openCodeServer: &openCodeServer{
			url: server.URL, password: password, directory: "/work", client: server.Client(),
		}},
		runCtx:       ctx,
		streamNotify: make(chan struct{}),
	}
}

func (r *Conversation) streamSnapshot() []StreamEvent {
	r.streamMu.Lock()
	defer r.streamMu.Unlock()
	out := make([]StreamEvent, len(r.streamEvents))
	for i, event := range r.streamEvents {
		out[i] = r.materializeStreamEventLocked(event, true)
	}
	return out
}

func TestOpenCodeFollowReportsTheChildSessionsFromTheServerEvents(t *testing.T) {
	server := fakeOpenCodeEvents(t, "secret")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	conversation := followingConversation(ctx, server, "secret")
	if err := conversation.updateACPSession("ses_root"); err != nil {
		t.Fatal(err)
	}

	ended := ThreadEvent{ID: "ses_child", Status: StatusCompleted, Title: "Read a.txt (@general subagent)", Prompt: "Read a.txt and report its first word."}
	deadline := time.Now().Add(10 * time.Second)
	for !slices.ContainsFunc(conversation.streamSnapshot(), func(event StreamEvent) bool { return reflect.DeepEqual(event, ended) }) {
		if time.Now().After(deadline) {
			t.Fatalf("the child did not end; stream: %+v", conversation.streamSnapshot())
		}
		time.Sleep(10 * time.Millisecond)
	}

	var threads []ThreadEvent
	var childText, rootText string
	var work []string
	for _, event := range conversation.streamSnapshot() {
		switch event := event.(type) {
		case ThreadEvent:
			threads = append(threads, event)
		case TextEvent:
			if event.ThreadID == "ses_child" {
				childText = event.Text
			} else {
				rootText += event.Delta
			}
		case ActivityEvent:
			work = append(work, string(event.ThreadID)+" "+string(event.Status)+" "+event.Label)
		}
	}
	want := []ThreadEvent{
		{ID: "ses_child", Status: StatusRunning, Title: "Read a.txt (@general subagent)"},
		{ID: "ses_child", Status: StatusRunning, Title: "Read a.txt (@general subagent)", Prompt: "Read a.txt and report its first word."},
		{ID: "ses_nested", ParentID: "ses_child", Status: StatusRunning, Title: "Nested check"},
		{ID: "ses_nested", ParentID: "ses_child", Status: StatusCompleted, Title: "Nested check"},
		ended,
	}
	if !reflect.DeepEqual(threads, want) {
		t.Fatalf("threads = %+v\nwant %+v", threads, want)
	}
	if childText != "The first word is hello." || rootText != "" {
		t.Fatalf("child text %q, root text %q: the child's text must stay out of the reply", childText, rootText)
	}
	if want := []string{"ses_child running /work/a.txt", "ses_child completed /work/a.txt"}; !reflect.DeepEqual(work, want) {
		t.Fatalf("work = %q, want %q", work, want)
	}
}

func TestAnOpenCodeFollowThatCannotConnectSaysSoAndTheTurnGoesOn(t *testing.T) {
	server := fakeOpenCodeEvents(t, "secret")
	conversation := followingConversation(t.Context(), server, "wrong")
	if err := conversation.updateACPSession("ses_root"); err != nil {
		t.Fatalf("a failed follow failed the session: %v", err)
	}
	conversation.mu.Lock()
	stderr := conversation.stderr.String()
	conversation.mu.Unlock()
	if !strings.Contains(stderr, "a3: follow the opencode subagents") || !strings.Contains(stderr, "401") {
		t.Fatalf("stderr = %q, want the failed follow", stderr)
	}
}

func TestReadServerSentEventsJoinsTheDataLinesOfOneEvent(t *testing.T) {
	stream := ": comment\nevent: message\ndata: {\"a\":\ndata:1}\n\ndata: {\"b\":2}\n\n"
	var events []string
	if err := readServerSentEvents(strings.NewReader(stream), 1<<10, func(data []byte) { events = append(events, string(data)) }); err != nil {
		t.Fatal(err)
	}
	if want := []string{"{\"a\":\n1}", `{"b":2}`}; !reflect.DeepEqual(events, want) {
		t.Fatalf("events = %q, want %q", events, want)
	}
	if err := readServerSentEvents(strings.NewReader("data: "+strings.Repeat("x", 2<<10)+"\n\n"), 1<<10, func([]byte) {}); err == nil {
		t.Fatal("an event over the limit did not fail the read")
	}
}

func TestChildWorkStartsAThreadBeforeItsWorkAndEndsItAfter(t *testing.T) {
	conversation := &Conversation{req: Request{Provider: Antigravity}, streamNotify: make(chan struct{})}
	conversation.appendChildWork(providers.StreamEvent{
		Threads: []providers.Thread{{ID: "c", Status: "completed"}, {ID: "c", Status: "running", Title: "Child"}},
		Text:    []providers.TextFragment{{ID: "t", ThreadID: "c", Text: "done", Complete: true}},
	})
	var order []string
	for _, event := range conversation.streamSnapshot() {
		switch event := event.(type) {
		case ThreadEvent:
			order = append(order, "thread "+string(event.Status))
		case TextEvent:
			order = append(order, "text "+string(event.ThreadID))
		}
	}
	if want := []string{"thread running", "text c", "thread completed"}; !reflect.DeepEqual(order, want) {
		t.Fatalf("order = %q, want %q", order, want)
	}
}

func TestACPPromptInactivityTimeout(t *testing.T) {
	if got := acpPromptInactivityTimeout(Antigravity); got != antigravityPromptInactivityTimeout {
		t.Fatalf("acpPromptInactivityTimeout(Antigravity) = %v, want %v", got, antigravityPromptInactivityTimeout)
	}
	if got := acpPromptInactivityTimeout(Opencode); got != 0 {
		t.Fatalf("acpPromptInactivityTimeout(Opencode) = %v, want 0", got)
	}
}
