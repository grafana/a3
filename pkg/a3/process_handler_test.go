// Test overview:
//
// System under test: ProcessHandler callbacks and handler composition during a3 process lifecycles.
// These tests exercise lifecycle event ordering, additive context propagation, fan-out, per-handler context threading, and panic isolation.
// The suite protects o11y hooks from changing process behavior or breaking peer handlers.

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

type processHandlerContextKey struct{}

func TestProcessHandlerReceivesLifecycle(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	handler := &recordingProcessHandler{name: "primary"}
	c, cleanup := NewClient(
		withProcessRunner(fake),
		WithStateDir(t.TempDir()),
		WithHandler(handler),
	)
	defer cleanup()

	workdir := t.TempDir()
	conversation := EncodeConversation(map[string]string{"claude": "session-123"})
	process, err := c.Enqueue(context.Background(), Request{
		Provider:       ProviderTestEcho,
		Workdir:        workdir,
		ConversationID: conversation,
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
	if start.Provider != ProviderTestEcho {
		t.Fatalf("start Provider = %q, want %q", start.Provider, ProviderTestEcho)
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
	if start.Conversation != conversation {
		t.Fatalf("start Conversation = %q, want %q", start.Conversation, conversation)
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
			t.Fatalf("handler context value = %q, want primary", got)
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

func TestWithHandlerIsAdditive(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	first := &recordingProcessHandler{name: "first"}
	second := &recordingProcessHandler{name: "second"}
	c, cleanup := NewClient(
		withProcessRunner(fake),
		WithStateDir(t.TempDir()),
		WithHandler(first),
		WithHandler(second),
	)
	defer cleanup()

	process, err := c.Enqueue(context.Background(), Request{Provider: ProviderTestEcho})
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

	assertHandledProcess(t, first, "first")
	assertHandledProcess(t, second, "second")
}

func TestProcessHandlerReceivesSafeCapturePayloadWithoutPersistingSecrets(t *testing.T) {
	t.Parallel()

	stateDir := t.TempDir()
	fake := newFakeRunner()
	handler := &recordingProcessHandler{name: "capture"}
	c, cleanup := NewClient(
		withProcessRunner(fake),
		WithStateDir(stateDir),
		WithHandler(handler),
	)
	defer cleanup()

	process, err := c.Enqueue(context.Background(), Request{
		Provider:    ProviderClaude,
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

func TestWithHandlerFansOutAndThreadsEachContext(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	first := &recordingProcessHandler{name: "first"}
	second := &recordingProcessHandler{name: "second"}
	c, cleanup := NewClient(
		withProcessRunner(fake),
		WithStateDir(t.TempDir()),
		WithHandler(first),
		WithHandler(second),
	)
	defer cleanup()

	process, err := c.Enqueue(context.Background(), Request{Provider: ProviderTestEcho})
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

	assertHandledProcess(t, first, "first")
	assertHandledProcess(t, second, "second")
}

func TestProcessHandlerPanicDoesNotAffectRunOrOtherHandlers(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	healthy := &recordingProcessHandler{name: "healthy"}
	c, cleanup := NewClient(
		withProcessRunner(fake),
		WithStateDir(t.TempDir()),
		WithHandler(panickingProcessHandler{}),
		WithHandler(healthy),
	)
	defer cleanup()

	process, err := c.Enqueue(context.Background(), Request{Provider: ProviderTestEcho})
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
	assertHandledProcess(t, healthy, "healthy")
}

func TestProcessHandlerFinishesProcessThatNeverStarted(t *testing.T) {
	t.Parallel()

	t.Run("start failure", func(t *testing.T) {
		fake := newFakeRunner()
		fake.failNext = 1
		healthy := &recordingProcessHandler{name: "healthy"}
		client, cleanup := NewClient(
			withProcessRunner(fake),
			WithStateDir(t.TempDir()),
			WithHandler(panickingProcessHandler{}),
			WithHandler(healthy),
		)
		defer cleanup()

		process, err := client.Enqueue(context.Background(), Request{Provider: ProviderTestEcho})
		if err != nil {
			t.Fatal(err)
		}
		result, err := process.Wait(context.Background())
		if err == nil || !strings.Contains(err.Error(), "fake start failure") {
			t.Fatalf("Wait error = %v, want fake start failure", err)
		}
		assertFinishedWithoutStart(t, healthy, result)
	})

	for _, test := range []struct {
		name   string
		cancel func(*Process, context.CancelFunc) error
	}{
		{name: "stop", cancel: func(process *Process, _ context.CancelFunc) error {
			return process.Stop(context.Background(), false)
		}},
		{name: "owner context", cancel: func(_ *Process, cancel context.CancelFunc) error {
			cancel()
			return nil
		}},
	} {
		t.Run("queued cancellation/"+test.name, func(t *testing.T) {
			fake := newFakeRunner()
			healthy := &recordingProcessHandler{name: "healthy"}
			client, cleanup := NewClient(
				withProcessRunner(fake),
				WithStateDir(t.TempDir()),
				WithMaxConcurrent(1),
				WithHandler(panickingProcessHandler{}),
				WithHandler(healthy),
			)
			defer cleanup()

			active, err := client.Enqueue(context.Background(), Request{Provider: ProviderTestEcho})
			if err != nil {
				t.Fatal(err)
			}
			activeSubprocess := fake.waitForProcess(t)
			ownerCtx, cancelOwner := context.WithCancel(context.Background())
			defer cancelOwner()
			queued, err := client.Enqueue(ownerCtx, Request{Provider: ProviderTestEcho})
			if err != nil {
				t.Fatal(err)
			}
			if err := test.cancel(queued, cancelOwner); err != nil {
				t.Fatal(err)
			}
			result, err := queued.Wait(context.Background())
			if !errors.Is(err, ErrStopped) {
				t.Fatalf("Wait error = %v, want ErrStopped", err)
			}
			activeSubprocess.finish(nil)
			if _, err := active.Wait(context.Background()); err != nil {
				t.Fatal(err)
			}
			assertFinishedWithoutStart(t, healthy, result)
		})
	}
}

func assertFinishedWithoutStart(t *testing.T, handler *recordingProcessHandler, result Result) {
	t.Helper()

	for _, start := range handler.startsSnapshot() {
		if start.ID == result.ID {
			t.Fatalf("Started called for process %q that never started", result.ID)
		}
	}
	count := 0
	for _, finish := range handler.finishesSnapshot() {
		if finish.ID != result.ID {
			continue
		}
		count++
		if !reflect.DeepEqual(finish, result) {
			t.Fatalf("finish result = %#v, want %#v", finish, result)
		}
	}
	if count != 1 {
		t.Fatalf("Finished calls for %q = %d, want 1", result.ID, count)
	}
}

func assertHandledProcess(t *testing.T, handler *recordingProcessHandler, name string) {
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

type recordingProcessHandler struct {
	name string

	mu            sync.Mutex
	starts        []ProcessInfo
	events        []Event
	finishes      []Result
	contextValues []string
}

func (h *recordingProcessHandler) Started(ctx context.Context, info ProcessInfo) context.Context {
	h.mu.Lock()
	h.starts = append(h.starts, info)
	h.mu.Unlock()
	return context.WithValue(ctx, processHandlerContextKey{}, h.name)
}

func (h *recordingProcessHandler) Event(ctx context.Context, event Event) {
	h.mu.Lock()
	h.events = append(h.events, event)
	h.contextValues = append(h.contextValues, contextValue(ctx))
	h.mu.Unlock()
}

func (h *recordingProcessHandler) Finished(ctx context.Context, result Result) {
	h.mu.Lock()
	h.finishes = append(h.finishes, result)
	h.contextValues = append(h.contextValues, contextValue(ctx))
	h.mu.Unlock()
}

func (h *recordingProcessHandler) startsSnapshot() []ProcessInfo {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]ProcessInfo(nil), h.starts...)
}

func (h *recordingProcessHandler) eventsSnapshot() []Event {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]Event(nil), h.events...)
}

func (h *recordingProcessHandler) finishesSnapshot() []Result {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]Result(nil), h.finishes...)
}

func (h *recordingProcessHandler) contextValuesSnapshot() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.contextValues...)
}

type panickingProcessHandler struct{}

func (panickingProcessHandler) Started(context.Context, ProcessInfo) context.Context {
	panic("start")
}

func (panickingProcessHandler) Event(context.Context, Event) {
	panic("event")
}

func (panickingProcessHandler) Finished(context.Context, Result) {
	panic("finish")
}

func contextValue(ctx context.Context) string {
	value, _ := ctx.Value(processHandlerContextKey{}).(string)
	return value
}
