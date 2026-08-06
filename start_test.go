// Test overview:
//
// System under test: immediate Client process startup.
// These tests protect synchronous startup errors, unconstrained concurrent
// starts, request snapshots, and request validation.

package a3

import (
	"context"
	"strings"
	"testing"

	"github.com/grafana/a3/pkg/codex"
)

func TestStartLaunchesEveryProcessImmediately(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()

	first, err := client.Start(context.Background(), Request{Provider: Gemini, Prompt: "first"})
	if err != nil {
		t.Fatal(err)
	}
	firstSubprocess := fake.waitForProcess(t)

	second, err := client.Start(context.Background(), Request{Provider: Gemini, Prompt: "second"})
	if err != nil {
		t.Fatal(err)
	}
	secondSubprocess := fake.waitForProcess(t)

	if first.ID() == "" || second.ID() == "" || first.ID() == second.ID() {
		t.Fatalf("process IDs = %q, %q; want distinct durable IDs", first.ID(), second.ID())
	}
	if got := promptArg(firstSubprocess.spec); got != "first" {
		t.Fatalf("first prompt = %q, want first", got)
	}
	if got := promptArg(secondSubprocess.spec); got != "second" {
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
	client, cleanup := newTestClient(withProcessRunner(fake))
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

func TestStartPreservesConversationContinuation(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation := Continuation("session-1")
	process, err := client.Start(context.Background(), Request{
		Name:         "ci-review",
		Provider:     TestEcho,
		Continuation: conversation,
	})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)

	subprocess.finish(nil)
	result, err := process.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Continuation != conversation {
		t.Fatalf("Conversation = %q, want %q", result.Continuation, conversation)
	}
}

func TestStartRejectsInvalidCodexSandboxBeforeLaunch(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()

	process, err := client.Start(context.Background(), Request{
		Provider: Codex,
		Codex:    codex.WithSandbox(codex.Sandbox("host-filesystem")),
	})
	if err == nil || !strings.Contains(err.Error(), `unsupported codex sandbox "host-filesystem"`) {
		t.Fatalf("Start process = %#v, error = %v", process, err)
	}
	if got := fake.processCount(); got != 0 {
		t.Fatalf("started processes = %d, want 0", got)
	}
}

func TestStartRejectsInvalidSkillPolicyBeforeLaunch(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()

	process, err := client.Start(context.Background(), Request{
		Provider: TestEcho,
		Skills:   SkillPolicy{Mode: SkillModeOnly},
	})
	if process != nil {
		subprocess := fake.waitForProcess(t)
		subprocess.finish(nil)
		if _, waitErr := process.Wait(context.Background()); waitErr != nil {
			t.Fatalf("cleanup launched process: %v", waitErr)
		}
	}
	if err == nil || !strings.Contains(err.Error(), "only skill policy") {
		t.Fatalf("Start process = %#v, error = %v", process, err)
	}
	if got := fake.processCount(); got != 0 {
		t.Fatalf("started processes = %d, want 0", got)
	}
}

func promptArg(spec CommandSpec) string {
	for i := 0; i < len(spec.Args)-1; i++ {
		if spec.Args[i] == "-p" || spec.Args[i] == "--prompt" {
			return spec.Args[i+1]
		}
	}
	return ""
}
