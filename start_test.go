// Test overview:
//
// System under test: immediate Client process startup.
// These tests protect synchronous startup errors, unconstrained concurrent
// starts, request snapshots, state persistence, and request validation.

package a3

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestStartLaunchesEveryProcessImmediately(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake), WithStateDir(t.TempDir()))
	defer cleanup()

	first, err := client.Start(context.Background(), Request{Provider: Claude, Prompt: "first"})
	if err != nil {
		t.Fatal(err)
	}
	firstSubprocess := fake.waitForProcess(t)

	second, err := client.Start(context.Background(), Request{Provider: Claude, Prompt: "second"})
	if err != nil {
		t.Fatal(err)
	}
	secondSubprocess := fake.waitForProcess(t)

	if first.ID() == "" || second.ID() == "" || first.ID() == second.ID() {
		t.Fatalf("process IDs = %q, %q; want distinct durable IDs", first.ID(), second.ID())
	}
	if got := poolPromptArg(firstSubprocess.spec); got != "first" {
		t.Fatalf("first prompt = %q, want first", got)
	}
	if got := poolPromptArg(secondSubprocess.spec); got != "second" {
		t.Fatalf("second prompt = %q, want second", got)
	}

	firstSubprocess.finish(nil)
	secondSubprocess.finish(nil)
	for _, process := range []*Conversation{first, second} {
		if _, err := process.Wait(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStartReturnsStartupFailureSynchronously(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	fake.failNext = 1
	client, cleanup := newTestClient(withProcessRunner(fake), WithStateDir(t.TempDir()))
	defer cleanup()

	process, err := client.Start(context.Background(), Request{Provider: TestEcho})
	if err == nil || !strings.Contains(err.Error(), "fake start failure") {
		t.Fatalf("Start error = %v, want fake start failure", err)
	}
	if process != nil {
		t.Fatalf("Start process = %#v, want nil after startup failure", process)
	}
	if got := client.trackedCount(); got != 0 {
		t.Fatalf("tracked processes = %d, want 0 after startup failure", got)
	}
}

func TestStartPreservesConversationAndPersistsRequestName(t *testing.T) {
	t.Parallel()

	stateDir := t.TempDir()
	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake), WithStateDir(stateDir))
	defer cleanup()
	conversation := EncodeConversationRefs(map[string]string{"testecho": "session-1"})
	process, err := client.Start(context.Background(), Request{
		Name:             "ci-review",
		Provider:         TestEcho,
		ConversationRefs: conversation,
	})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)

	deadline := time.Now().Add(time.Second)
	for {
		states, err := ListConversations(stateDir)
		if err != nil {
			t.Fatal(err)
		}
		if len(states) == 1 {
			if states[0].ID != process.ID() || states[0].Name != "ci-review" || states[0].ConversationRefs != conversation {
				t.Fatalf("process state = %#v", states[0])
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for named process state")
		}
		time.Sleep(time.Millisecond)
	}

	subprocess.finish(nil)
	result, err := process.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.ConversationRefs != conversation {
		t.Fatalf("Conversation = %q, want %q", result.ConversationRefs, conversation)
	}
}

func TestStartRejectsInvalidCodexSandboxBeforeLaunch(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake), WithStateDir(t.TempDir()))
	defer cleanup()

	process, err := client.Start(context.Background(), Request{
		Provider: Codex,
		Sandbox:  Sandbox("host-filesystem"),
	})
	if err == nil || !strings.Contains(err.Error(), `unsupported codex sandbox "host-filesystem"`) {
		t.Fatalf("Start process = %#v, error = %v", process, err)
	}
	if got := fake.processCount(); got != 0 {
		t.Fatalf("started processes = %d, want 0", got)
	}
}

func poolPromptArg(spec CommandSpec) string {
	for i := 0; i < len(spec.Args)-1; i++ {
		if spec.Args[i] == "-p" {
			return spec.Args[i+1]
		}
	}
	return ""
}
