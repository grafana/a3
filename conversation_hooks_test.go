// Test overview:
//
// System under test: ConversationHooks callbacks and composition during a3 conversation lifecycles.
// These tests exercise lifecycle event ordering, additive context propagation, fan-out, per-callback context threading, and panic isolation.
// The suite protects hooks from changing conversation behavior or breaking peer hooks.

package a3

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

type conversationHooksContextKey struct{}

func TestConversationHooksReceivesLifecycle(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	handler := &recordingConversationHooks{name: "primary"}
	c, cleanup := newTestClient(
		withProcessRunner(fake),
		WithStateDir(t.TempDir()),
		WithConversationHooks(handler.Hooks),
	)
	defer cleanup()

	workdir := t.TempDir()
	conversation := EncodeConversationRefs(map[string]string{"claude": "session-123"})
	process, err := c.Start(context.Background(), Request{
		Provider:         TestEcho,
		Workdir:          workdir,
		ConversationRefs: conversation,
	})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	<-process.ready

	starts := handler.startsSnapshot()
	if len(starts) != 1 {
		t.Fatalf("starts = %d, want 1", len(starts))
	}
	start := starts[0]
	if start.ID != process.ID() {
		t.Fatalf("start ID = %q, want %q", start.ID, process.ID())
	}
	if start.Provider != TestEcho {
		t.Fatalf("start Provider = %q, want %q", start.Provider, TestEcho)
	}
	if start.Workdir != workdir {
		t.Fatalf("start Workdir = %q, want %q", start.Workdir, workdir)
	}
	if start.PID != 1001 || start.PGID != 2001 {
		t.Fatalf("start process IDs = pid %d pgid %d, want pid 1001 pgid 2001", start.PID, start.PGID)
	}
	if start.Status != "running" {
		t.Fatalf("start Status = %q, want running", start.Status)
	}
	if start.ConversationRefs != conversation {
		t.Fatalf("start Conversation = %q, want %q", start.ConversationRefs, conversation)
	}
	if start.StartedAt.IsZero() || start.UpdatedAt.IsZero() {
		t.Fatalf("start times were not populated: %#v", start)
	}

	subprocess.stdout.WriteString("out\n")
	subprocess.stderr.WriteString("err\n")
	subprocess.finish(nil)

	result, err := process.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Output != "out\n" || result.Stderr != "err\n" || result.ExitCode != 0 {
		t.Fatalf("result = %#v", result)
	}
	assertResultTiming(t, result)

	events := handler.eventsSnapshot()
	assertEvent(t, events, EventStarted, "pid=1001 pgid=2001")
	assertEvent(t, events, EventStdout, "out")
	assertEvent(t, events, EventStderr, "err")
	assertEvent(t, events, EventExit, "exit=0")
	for _, got := range handler.contextValuesSnapshot() {
		if got != "primary" {
			t.Fatalf("callback context value = %q, want primary", got)
		}
	}

	finishes := handler.finishesSnapshot()
	if len(finishes) != 1 {
		t.Fatalf("finishes = %d, want 1", len(finishes))
	}
	if !reflect.DeepEqual(finishes[0], result) {
		t.Fatalf("finish result = %#v, want %#v", finishes[0], result)
	}
	if finishes[0].StartedAt != result.StartedAt {
		t.Fatalf("finish StartedAt = %v, want %v", finishes[0].StartedAt, result.StartedAt)
	}
	if finishes[0].FinishedAt != result.FinishedAt {
		t.Fatalf("finish FinishedAt = %v, want %v", finishes[0].FinishedAt, result.FinishedAt)
	}
	if finishes[0].Duration != result.Duration {
		t.Fatalf("finish Duration = %v, want %v", finishes[0].Duration, result.Duration)
	}
}

func TestWithConversationHooksIsAdditive(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	first := &recordingConversationHooks{name: "first"}
	second := &recordingConversationHooks{name: "second"}
	c, cleanup := newTestClient(
		withProcessRunner(fake),
		WithStateDir(t.TempDir()),
		WithConversationHooks(first.Hooks),
		WithConversationHooks(second.Hooks),
	)
	defer cleanup()

	process, err := c.Start(context.Background(), Request{Provider: TestEcho})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	<-process.ready
	subprocess.stdout.WriteString("answer\n")
	subprocess.finish(nil)
	if _, err := process.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}

	assertObservedConversation(t, first, "first")
	assertObservedConversation(t, second, "second")
}

func TestConversationHooksReceivesSafeCapturePayloadWithoutPersistingSecrets(t *testing.T) {
	t.Parallel()

	stateDir := t.TempDir()
	fake := newFakeRunner()
	handler := &recordingConversationHooks{name: "capture"}
	c, cleanup := newTestClient(
		withProcessRunner(fake),
		WithStateDir(stateDir),
		WithConversationHooks(handler.Hooks),
	)
	defer cleanup()

	process, err := c.Start(context.Background(), Request{
		Provider:    Claude,
		Model:       "claude-sonnet",
		Prompt:      "summarize secret-token",
		CommandPath: "/opt/a3/bin/claude",
		ExtraArgs:   []string{"--flag", "arg-secret-token"},
		Env:         []string{"A3_SECRET=env-secret-token"},
	})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	<-process.ready

	starts := handler.startsSnapshot()
	if len(starts) != 1 {
		t.Fatalf("starts = %d, want 1", len(starts))
	}
	start := starts[0]
	if start.Prompt != "summarize secret-token" {
		t.Fatalf("start Prompt = %q, want request prompt", start.Prompt)
	}
	if start.CommandPath != "/opt/a3/bin/claude" {
		t.Fatalf("start CommandPath = %q, want command path", start.CommandPath)
	}
	if start.CommandArgCount != 10 {
		t.Fatalf("start CommandArgCount = %d, want 10", start.CommandArgCount)
	}
	if start.ModelName != "claude-sonnet" {
		t.Fatalf("start ModelName = %q, want claude-sonnet", start.ModelName)
	}

	statePath := filepath.Join(stateDir, process.ID()+".json")
	stateBytes, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	state := string(stateBytes)
	for _, secret := range []string{"summarize secret-token", "arg-secret-token", "env-secret-token", "--model", "--flag"} {
		if strings.Contains(state, secret) {
			t.Fatalf("process state leaked %q: %s", secret, state)
		}
	}
	if !strings.Contains(state, `"command_path": "/opt/a3/bin/claude"`) {
		t.Fatalf("process state did not include command_path: %s", state)
	}
	if !strings.Contains(state, `"command_arg_count": 10`) {
		t.Fatalf("process state did not include command_arg_count: %s", state)
	}
	if !strings.Contains(state, `"model_name": "claude-sonnet"`) {
		t.Fatalf("process state did not include model_name: %s", state)
	}

	subprocess.finish(nil)
	if _, err := process.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestWithConversationHooksFansOutAndThreadsEachContext(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	first := &recordingConversationHooks{name: "first"}
	second := &recordingConversationHooks{name: "second"}
	c, cleanup := newTestClient(
		withProcessRunner(fake),
		WithStateDir(t.TempDir()),
		WithConversationHooks(first.Hooks),
		WithConversationHooks(second.Hooks),
	)
	defer cleanup()

	process, err := c.Start(context.Background(), Request{Provider: TestEcho})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	<-process.ready
	subprocess.stdout.WriteString("answer\n")
	subprocess.finish(nil)
	if _, err := process.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}

	assertObservedConversation(t, first, "first")
	assertObservedConversation(t, second, "second")
}

func TestConversationHooksPanicDoesNotAffectRunOrOtherHandlers(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	healthy := &recordingConversationHooks{name: "healthy"}
	c, cleanup := newTestClient(
		withProcessRunner(fake),
		WithStateDir(t.TempDir()),
		WithConversationHooks(panickingConversationHooks),
		WithConversationHooks(healthy.Hooks),
	)
	defer cleanup()

	process, err := c.Start(context.Background(), Request{Provider: TestEcho})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	subprocess.stdout.WriteString("answer\n")
	subprocess.finish(errors.New("boom"))

	result, err := process.Wait(context.Background())
	if err == nil {
		t.Fatal("Wait error = nil, want process error")
	}
	if result.ExitCode == 0 {
		t.Fatalf("ExitCode = %d, want nonzero", result.ExitCode)
	}
	assertObservedConversation(t, healthy, "healthy")
}

func TestConversationHooksIgnoresProcessThatFailsToStart(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	fake.failNext = 1
	healthy := &recordingConversationHooks{name: "healthy"}
	client, cleanup := newTestClient(
		withProcessRunner(fake),
		WithStateDir(t.TempDir()),
		WithConversationHooks(panickingConversationHooks),
		WithConversationHooks(healthy.Hooks),
	)
	defer cleanup()

	process, err := client.Start(context.Background(), Request{Provider: TestEcho})
	if err == nil || !strings.Contains(err.Error(), "fake start failure") {
		t.Fatalf("Start error = %v, want fake start failure", err)
	}
	if process != nil {
		t.Fatalf("Start process = %#v, want nil", process)
	}
	if got := len(healthy.startsSnapshot()); got != 0 {
		t.Fatalf("callback starts = %d, want 0", got)
	}
	if got := len(healthy.finishesSnapshot()); got != 0 {
		t.Fatalf("callback finishes = %d, want 0", got)
	}
	if got := len(healthy.eventsSnapshot()); got != 0 {
		t.Fatalf("callback events = %d, want 0", got)
	}
}

func assertObservedConversation(t *testing.T, handler *recordingConversationHooks, name string) {
	t.Helper()

	if got := len(handler.startsSnapshot()); got != 1 {
		t.Fatalf("%s starts = %d, want 1", name, got)
	}
	if got := len(handler.finishesSnapshot()); got != 1 {
		t.Fatalf("%s finishes = %d, want 1", name, got)
	}
	assertEvent(t, handler.eventsSnapshot(), EventExit, "exit=")
	for _, got := range handler.contextValuesSnapshot() {
		if got != name {
			t.Fatalf("%s context value = %q, want %q", name, got, name)
		}
	}
}

func assertEvent(t *testing.T, events []Event, typ EventType, dataContains string) {
	t.Helper()

	for _, event := range events {
		if event.Type == typ && strings.Contains(event.Data, dataContains) {
			return
		}
	}
	t.Fatalf("event %q containing %q not found in %#v", typ, dataContains, events)
}

func assertResultTiming(t *testing.T, result Result) {
	t.Helper()

	if result.StartedAt.IsZero() {
		t.Fatal("StartedAt is zero")
	}
	if result.FinishedAt.IsZero() {
		t.Fatal("FinishedAt is zero")
	}
	if result.FinishedAt.Before(result.StartedAt) {
		t.Fatalf("FinishedAt = %v, want >= StartedAt %v", result.FinishedAt, result.StartedAt)
	}
	if result.Duration != result.FinishedAt.Sub(result.StartedAt) {
		t.Fatalf("Duration = %v, want %v", result.Duration, result.FinishedAt.Sub(result.StartedAt))
	}
}

type recordingConversationHooks struct {
	name string

	mu            sync.Mutex
	starts        []ConversationInfo
	events        []Event
	finishes      []Result
	contextValues []string
}

func (h *recordingConversationHooks) Hooks(ctx context.Context, event ConversationLifecycleEvent) context.Context {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch event.Kind {
	case ConversationLifecycleStarted:
		h.starts = append(h.starts, event.Started)
		return context.WithValue(ctx, conversationHooksContextKey{}, h.name)
	case ConversationLifecycleActivity:
		h.events = append(h.events, event.Activity)
		h.contextValues = append(h.contextValues, conversationHooksContextValue(ctx))
	case ConversationLifecycleFinished:
		h.finishes = append(h.finishes, event.Finished)
		h.contextValues = append(h.contextValues, conversationHooksContextValue(ctx))
	}
	return ctx
}

func (h *recordingConversationHooks) startsSnapshot() []ConversationInfo {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]ConversationInfo(nil), h.starts...)
}

func (h *recordingConversationHooks) eventsSnapshot() []Event {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]Event(nil), h.events...)
}

func (h *recordingConversationHooks) finishesSnapshot() []Result {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]Result(nil), h.finishes...)
}

func (h *recordingConversationHooks) contextValuesSnapshot() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.contextValues...)
}

func panickingConversationHooks(context.Context, ConversationLifecycleEvent) context.Context {
	panic("lifecycle")
}

func conversationHooksContextValue(ctx context.Context) string {
	value, _ := ctx.Value(conversationHooksContextKey{}).(string)
	return value
}
