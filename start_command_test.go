// Test overview:
//
// System under test: the exact-command Client entry point.
// These tests exercise command fidelity, request metadata, input, hooks,
// stopping, waiting, and immediate concurrent starts.
// The suite protects callers that need a3 lifecycle ownership around a command
// whose argv must not be rebuilt by a provider adapter.

package a3

import (
	"context"
	"errors"
	"io"
	"reflect"
	"testing"
	"time"
)

func TestStartCommandRunsExactSpecWithRequestMetadata(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	handler := &recordingConversationHooks{name: "exact-command"}
	client, cleanup := newTestClient(
		withProcessRunner(fake),
		WithHook(handler.Hook),
	)
	defer cleanup()

	conversation := Continuation("thread-123")
	req := Request{
		Provider:     Codex,
		Prompt:       "request prompt metadata",
		Workdir:      "/request/workdir",
		CommandPath:  "/request/provider-command",
		Continuation: conversation,
		ExtraArgs:    []string{"--model", "request-model"},
		Env:          []string{"REQUEST_ENV=ignored"},
	}
	spec := CommandSpec{
		Path:    "/opt/codex-app-server",
		Args:    []string{"app-server", "--stdio"},
		Env:     []string{"EXACT_ENV=kept"},
		Workdir: "/exact/workdir",
	}
	wantSpec := CommandSpec{
		Path:    spec.Path,
		Args:    append([]string(nil), spec.Args...),
		Env:     append([]string(nil), spec.Env...),
		Workdir: spec.Workdir,
	}

	process, err := client.StartCommand(context.Background(), req, spec)
	if err != nil {
		t.Fatal(err)
	}

	// StartCommand is a snapshot and must not retain caller-owned slices.
	req.ExtraArgs[1] = "mutated-request-model"
	spec.Args[0] = "mutated-command"
	spec.Env[0] = "MUTATED=yes"
	subprocess := fake.waitForProcess(t)
	if got := subprocess.spec; !reflect.DeepEqual(got, wantSpec) {
		t.Fatalf("started spec = %#v, want exact %#v", got, wantSpec)
	}

	starts := waitForHooksStarts(t, handler, 1)
	if len(starts) != 1 {
		t.Fatalf("hooks starts = %d, want 1", len(starts))
	}
	start := starts[0]
	if start.Provider != Codex || start.Prompt != "request prompt metadata" {
		t.Fatalf("hooks request metadata = provider %q prompt %q", start.Provider, start.Prompt)
	}
	if start.CommandPath != wantSpec.Path || start.CommandArgCount != len(wantSpec.Args) || start.Workdir != wantSpec.Workdir {
		t.Fatalf("hooks command metadata = %#v, want exact command metadata", start)
	}

	input := process.Input()
	if _, err := io.WriteString(input, `{"method":"initialize"}`); err != nil {
		t.Fatal(err)
	}
	if err := input.Close(); err != nil {
		t.Fatal(err)
	}
	if got := subprocess.stdin.String(); got != "{\"method\":\"initialize\"}\n" {
		t.Fatalf("stdin = %q", got)
	}

	subprocess.stdout.WriteString(`{"method":"item/agentMessage/delta","params":{"itemId":"message-1","delta":"hello"}}` + "\n")
	subprocess.finish(nil)
	result, err := process.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Provider != Codex || result.Continuation != conversation {
		t.Fatalf("result request metadata = provider %q conversation %q", result.Provider, result.Continuation)
	}
	if result.Message != "hello" {
		t.Fatalf("result Message = %q, want provider-aware stream parsing", result.Message)
	}
}

func TestStartCommandIgnoresSkillPolicy(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()

	want := CommandSpec{Path: "/exact/provider", Args: []string{"serve"}, Workdir: "/exact/workdir"}
	process, err := client.StartCommand(context.Background(), Request{
		Provider: Codex,
		Skills: SkillPolicy{
			Mode:       SkillModeNone,
			Skills:     []SkillRef{{Name: "contradictory"}},
			ExtraRoots: []string{"/also/contradictory"},
		},
	}, want)
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	if !reflect.DeepEqual(subprocess.spec, want) {
		t.Fatalf("started spec = %#v, want exact %#v", subprocess.spec, want)
	}
	subprocess.finish(nil)
	if _, err := process.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestStartCommandSupportsStopAndWait(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()

	process, err := client.StartCommand(context.Background(), Request{Provider: Codex}, CommandSpec{Path: "codex", Args: []string{"app-server"}})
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
	if !subprocess.killed {
		t.Fatal("exact-command process was not killed")
	}
	if _, err := process.Wait(context.Background()); !errors.Is(err, ErrStopped) {
		t.Fatalf("Wait error = %v, want ErrStopped", err)
	}
}

func TestStartCommandLaunchesEveryCommandImmediately(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()

	first, err := client.StartCommand(context.Background(), Request{Provider: Codex}, CommandSpec{Path: "first"})
	if err != nil {
		t.Fatal(err)
	}
	firstSubprocess := fake.waitForProcess(t)

	second, err := client.StartCommand(context.Background(), Request{Provider: Codex}, CommandSpec{Path: "second"})
	if err != nil {
		t.Fatal(err)
	}
	secondSubprocess := fake.waitForProcess(t)

	firstSubprocess.finish(nil)
	secondSubprocess.finish(nil)
	for _, process := range []*Conversation{first, second} {
		if _, err := process.Wait(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
}

func waitForHooksStarts(t *testing.T, hooks *recordingConversationHooks, count int) []ConversationInfo {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		starts := hooks.startsSnapshot()
		if len(starts) >= count {
			return starts
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d hooks starts", count)
	return nil
}
