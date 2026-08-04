// Test overview:
//
// System under test: provider-neutral process lifecycle snapshots in Process.Stream.
// These tests protect lifecycle ordering, terminal classification, replay,
// provider independence, Ask delegation, and journal closure.

package a3

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/grafana/a3/pkg/a3/internal/codexapp"
)

func TestProcessLifecycleStreamSuccessAndReplay(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := NewClient(withProcessRunner(fake), WithStateDir(t.TempDir()))
	defer cleanup()

	process, err := client.Enqueue(context.Background(), Request{Provider: ProviderTestEcho})
	if err != nil {
		t.Fatal(err)
	}
	live := process.Stream(context.Background())
	subprocess := fake.waitForProcess(t)
	subprocess.stdout.WriteString("hello\n")
	subprocess.finish(nil)

	result, err := process.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := collectLifecycleStream(live)
	if len(got) != 4 {
		t.Fatalf("events = %#v, want queued, running, text, completed", got)
	}

	queued := requireProcessEvent(t, got[0], ProcessStateQueued)
	assertProcessSnapshot(t, queued, process.ID(), ProviderTestEcho, 0, 0, -1)
	running := requireProcessEvent(t, got[1], ProcessStateRunning)
	assertProcessSnapshot(t, running, process.ID(), ProviderTestEcho, subprocess.pid, subprocess.pgid, -1)
	text, ok := got[2].(TextEvent)
	if !ok || text.Delta != "hello\n" {
		t.Fatalf("text event = %#v, want hello delta", got[2])
	}
	completed := requireProcessEvent(t, got[3], ProcessStateCompleted)
	assertProcessSnapshot(t, completed, process.ID(), ProviderTestEcho, subprocess.pid, subprocess.pgid, result.ExitCode)
	if queued.Time.IsZero() || running.Time.Before(queued.Time) || completed.Time.Before(running.Time) {
		t.Fatalf("event times = queued %v, running %v, completed %v", queued.Time, running.Time, completed.Time)
	}

	process.streamMu.Lock()
	closed := process.streamClosed
	process.streamMu.Unlock()
	if !closed {
		t.Fatal("Wait returned before the process stream was finalized")
	}

	replayed := collectLifecycleStream(process.Stream(context.Background()))
	if !reflect.DeepEqual(replayed, got) {
		t.Fatalf("replayed events = %#v, want %#v", replayed, got)
	}
}

func TestProcessLifecycleStreamTerminalOutcomes(t *testing.T) {
	t.Run("startup failure", func(t *testing.T) {
		fake := newFakeRunner()
		fake.failNext = 1
		client, cleanup := NewClient(withProcessRunner(fake), WithStateDir(t.TempDir()))
		defer cleanup()

		process, err := client.Enqueue(context.Background(), Request{Provider: ProviderGemini})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := process.Wait(context.Background()); err == nil || !strings.Contains(err.Error(), "fake start failure") {
			t.Fatalf("Wait error = %v, want startup failure", err)
		}
		assertLifecycle(t, process, []ProcessState{ProcessStateQueued, ProcessStateFailed}, 0, 0, -1)
	})

	t.Run("running process failure", func(t *testing.T) {
		fake := newFakeRunner()
		client, cleanup := NewClient(withProcessRunner(fake), WithStateDir(t.TempDir()))
		defer cleanup()

		process, err := client.Enqueue(context.Background(), Request{Provider: ProviderClaude})
		if err != nil {
			t.Fatal(err)
		}
		subprocess := fake.waitForProcess(t)
		exitErr := exec.Command("sh", "-c", "exit 23").Run()
		if exitErr == nil {
			t.Fatal("test command unexpectedly succeeded")
		}
		subprocess.finish(exitErr)
		result, err := process.Wait(context.Background())
		if err == nil {
			t.Fatal("Wait succeeded for failed process")
		}
		if result.ExitCode != 23 {
			t.Fatalf("ExitCode = %d, want 23", result.ExitCode)
		}
		assertLifecycle(t, process, []ProcessState{ProcessStateQueued, ProcessStateRunning, ProcessStateFailed}, subprocess.pid, subprocess.pgid, 23)
	})

	t.Run("non-process failure with zero exit", func(t *testing.T) {
		statePath := filepath.Join(t.TempDir(), "not-a-directory")
		if err := os.WriteFile(statePath, []byte("file"), 0o600); err != nil {
			t.Fatal(err)
		}
		fake := newFakeRunner()
		client, cleanup := NewClient(withProcessRunner(fake), WithStateDir(statePath))
		defer cleanup()

		process, err := client.Enqueue(context.Background(), Request{Provider: ProviderCursor})
		if err != nil {
			t.Fatal(err)
		}
		subprocess := fake.waitForProcess(t)
		subprocess.finish(nil)
		result, err := process.Wait(context.Background())
		if err == nil || !strings.Contains(err.Error(), "persist exited process state") {
			t.Fatalf("Wait error = %v, want persistence failure", err)
		}
		if result.ExitCode != 0 {
			t.Fatalf("ExitCode = %d, want 0", result.ExitCode)
		}
		assertLifecycle(t, process, []ProcessState{ProcessStateQueued, ProcessStateRunning, ProcessStateFailed}, subprocess.pid, subprocess.pgid, 0)
	})

	t.Run("running stop", func(t *testing.T) {
		fake := newFakeRunner()
		client, cleanup := NewClient(withProcessRunner(fake), WithStateDir(t.TempDir()))
		defer cleanup()

		process, err := client.Enqueue(context.Background(), Request{Provider: ProviderQwen})
		if err != nil {
			t.Fatal(err)
		}
		subprocess := fake.waitForProcess(t)
		go func() {
			<-subprocess.killCh
			subprocess.finish(nil)
		}()
		if err := process.Stop(context.Background(), true); err != nil {
			t.Fatal(err)
		}
		if _, err := process.Wait(context.Background()); !errors.Is(err, ErrStopped) {
			t.Fatalf("Wait error = %v, want ErrStopped", err)
		}
		assertLifecycle(t, process, []ProcessState{ProcessStateQueued, ProcessStateRunning, ProcessStateStopped}, subprocess.pid, subprocess.pgid, 0)
	})
}

func TestQueuedProcessLifecycleStopsWithoutIdentifiers(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := NewClient(withProcessRunner(fake), WithStateDir(t.TempDir()), WithMaxConcurrent(1))
	defer cleanup()

	active, err := client.Enqueue(context.Background(), Request{Provider: ProviderTestEcho})
	if err != nil {
		t.Fatal(err)
	}
	activeSubprocess := fake.waitForProcess(t)
	queued, err := client.Enqueue(context.Background(), Request{Provider: ProviderOpencode})
	if err != nil {
		t.Fatal(err)
	}
	if err := queued.Stop(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if _, err := queued.Wait(context.Background()); !errors.Is(err, ErrStopped) {
		t.Fatalf("Wait error = %v, want ErrStopped", err)
	}
	assertLifecycle(t, queued, []ProcessState{ProcessStateQueued, ProcessStateStopped}, 0, 0, -1)

	activeSubprocess.finish(nil)
	if _, err := active.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestProcessLifecycleIsSharedByEveryProvider(t *testing.T) {
	providers := []Provider{
		ProviderClaude,
		ProviderCodex,
		ProviderGemini,
		ProviderCursor,
		ProviderQwen,
		ProviderOpencode,
		ProviderPi,
		ProviderTestEcho,
	}
	for _, provider := range providers {
		t.Run(string(provider), func(t *testing.T) {
			t.Parallel()

			fake := newFakeRunner()
			client, cleanup := NewClient(withProcessRunner(fake), WithStateDir(t.TempDir()))
			defer cleanup()
			process, err := client.EnqueueCommand(context.Background(), Request{Provider: provider}, CommandSpec{Path: "agent"})
			if err != nil {
				t.Fatal(err)
			}
			subprocess := fake.waitForProcess(t)
			subprocess.finish(nil)
			if _, err := process.Wait(context.Background()); err != nil {
				t.Fatal(err)
			}
			assertLifecycle(t, process, []ProcessState{ProcessStateQueued, ProcessStateRunning, ProcessStateCompleted}, subprocess.pid, subprocess.pgid, 0)
		})
	}
}

func TestAskUsesSharedProcessLifecycle(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := NewClient(withProcessRunner(fake), WithStateDir(t.TempDir()))
	defer cleanup()
	type askResult struct {
		result Result
		err    error
	}
	answered := make(chan askResult, 1)
	go func() {
		result, err := client.Ask(context.Background(), Request{Provider: ProviderTestEcho, Prompt: "question"})
		answered <- askResult{result: result, err: err}
	}()

	subprocess := fake.waitForProcess(t)
	client.mu.Lock()
	var process *Process
	for tracked := range client.tracked {
		process = tracked
	}
	client.mu.Unlock()
	if process == nil {
		t.Fatal("Ask did not use a tracked Process")
	}
	waitForStdin(t, subprocess.stdin, "question\n", true)
	subprocess.stdout.WriteString("answer\n")
	subprocess.finish(nil)
	got := <-answered
	if got.err != nil {
		t.Fatal(got.err)
	}
	if got.result.Message != "answer\n" {
		t.Fatalf("Message = %q, want answer", got.result.Message)
	}
	assertLifecycle(t, process, []ProcessState{ProcessStateQueued, ProcessStateRunning, ProcessStateCompleted}, subprocess.pid, subprocess.pgid, 0)
}

func TestProcessStreamRejectsLateMutationsAfterTerminal(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := NewClient(withProcessRunner(fake), WithStateDir(t.TempDir()))
	defer cleanup()
	process, err := client.Enqueue(context.Background(), Request{Provider: ProviderTestEcho})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	subprocess.stdout.WriteString("done\n")
	subprocess.finish(nil)
	if _, err := process.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}

	before := collectLifecycleStream(process.Stream(context.Background()))
	process.appendStreamDelta("late", "late text")
	process.appendActivity(ActivityEvent{ID: "late-tool", Status: ActivityStatusRunning})
	process.appendCodexActivity(codexapp.Activity{ID: "late-codex", Status: string(ActivityStatusRunning)})
	process.settleActivities(ActivityStatusFailed, time.Now())
	after := collectLifecycleStream(process.Stream(context.Background()))
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("events after late callbacks = %#v, want unchanged %#v", after, before)
	}
	if got := process.streamMessage(); got != "done\n" {
		t.Fatalf("Message after late callback = %q, want done", got)
	}
	last := requireProcessEvent(t, after[len(after)-1], ProcessStateCompleted)
	if last.ExitCode != 0 {
		t.Fatalf("terminal event = %#v", last)
	}
}

func TestStopAfterTerminalProcessEventDoesNotSignalProcess(t *testing.T) {
	fake := newFakeRunner()
	handler := &finishedBarrierHandler{
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	client, cleanup := NewClient(
		withProcessRunner(fake),
		WithStateDir(t.TempDir()),
		WithHandler(handler),
	)
	defer cleanup()
	defer func() {
		select {
		case <-handler.release:
		default:
			close(handler.release)
		}
	}()

	process, err := client.Enqueue(context.Background(), Request{Provider: ProviderTestEcho})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	subprocess.finish(nil)
	events := collectLifecycleStream(process.Stream(context.Background()))
	requireProcessEvent(t, events[len(events)-1], ProcessStateCompleted)
	<-handler.entered

	stopDone := make(chan error, 1)
	go func() {
		stopDone <- process.Stop(context.Background(), false)
	}()
	select {
	case signal := <-subprocess.sigCh:
		t.Fatalf("Stop signaled a process after terminal event: %v", signal)
	case <-time.After(50 * time.Millisecond):
	}
	close(handler.release)
	if err := <-stopDone; err != nil {
		t.Fatalf("Stop after terminal event: %v", err)
	}
}

func assertLifecycle(t *testing.T, process *Process, want []ProcessState, terminalPID, terminalPGID, terminalExit int) {
	t.Helper()
	events := collectLifecycleStream(process.Stream(context.Background()))
	var lifecycle []ProcessEvent
	for _, raw := range events {
		if event, ok := raw.(ProcessEvent); ok {
			lifecycle = append(lifecycle, event)
		}
	}
	states := make([]ProcessState, len(lifecycle))
	for i, event := range lifecycle {
		states[i] = event.State
		if event.ID != process.ID() || event.Provider != process.req.Provider || event.Time.IsZero() {
			t.Fatalf("lifecycle event %d = %#v", i, event)
		}
	}
	if !reflect.DeepEqual(states, want) {
		t.Fatalf("lifecycle states = %#v, want %#v (all events %#v)", states, want, events)
	}
	terminal := lifecycle[len(lifecycle)-1]
	if terminal.PID != terminalPID || terminal.PGID != terminalPGID || terminal.ExitCode != terminalExit {
		t.Fatalf("terminal event = %#v, want pid=%d pgid=%d exit=%d", terminal, terminalPID, terminalPGID, terminalExit)
	}
	if raw := events[len(events)-1]; raw != terminal {
		t.Fatalf("last stream event = %#v, want terminal %#v", raw, terminal)
	}
}

func collectLifecycleStream(stream <-chan StreamEvent) []StreamEvent {
	var events []StreamEvent
	for event := range stream {
		events = append(events, event)
	}
	return events
}

func requireProcessEvent(t *testing.T, raw StreamEvent, state ProcessState) ProcessEvent {
	t.Helper()
	event, ok := raw.(ProcessEvent)
	if !ok || event.State != state {
		t.Fatalf("event = %#v, want ProcessEvent state %q", raw, state)
	}
	return event
}

func assertProcessSnapshot(t *testing.T, event ProcessEvent, id string, provider Provider, pid, pgid, exitCode int) {
	t.Helper()
	if event.ID != id || event.Provider != provider || event.PID != pid || event.PGID != pgid || event.ExitCode != exitCode || event.Time.IsZero() {
		t.Fatalf("process event = %#v, want id=%q provider=%q pid=%d pgid=%d exit=%d", event, id, provider, pid, pgid, exitCode)
	}
}
