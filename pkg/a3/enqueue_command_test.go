// Test overview:
//
// System under test: the exact-command Client entry point.
// These tests exercise command fidelity, request metadata, input, handlers,
// stopping, waiting, and the shared client concurrency limit.
// The suite protects callers that need A3 lifecycle ownership around a command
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

func TestEnqueueCommandRunsExactSpecWithRequestMetadata(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	handler := &recordingProcessHandler{name: "exact-command"}
	client, cleanup := NewClient(
		withProcessRunner(fake),
		WithStateDir(t.TempDir()),
		WithHandler(handler),
	)
	defer cleanup()

	conversation := EncodeConversation(map[string]string{"codex": "thread-123"})
	req := Request{
		Provider:       ProviderCodex,
		Prompt:         "request prompt metadata",
		Workdir:        "/request/workdir",
		CommandPath:    "/request/provider-command",
		ConversationID: conversation,
		ExtraArgs:      []string{"--model", "request-model"},
		Env:            []string{"REQUEST_ENV=ignored"},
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

	process, err := client.EnqueueCommand(context.Background(), req, spec)
	if err != nil {
		t.Fatal(err)
	}

	// EnqueueCommand is a snapshot and must not retain caller-owned slices.
	req.ExtraArgs[1] = "mutated-request-model"
	spec.Args[0] = "mutated-command"
	spec.Env[0] = "MUTATED=yes"
	subprocess := fake.waitForProcess(t)
	if got := subprocess.spec; !reflect.DeepEqual(got, wantSpec) {
		t.Fatalf("started spec = %#v, want exact %#v", got, wantSpec)
	}

	starts := waitForHandlerStarts(t, handler, 1)
	if len(starts) != 1 {
		t.Fatalf("handler starts = %d, want 1", len(starts))
	}
	start := starts[0]
	if start.Provider != ProviderCodex || start.Prompt != "request prompt metadata" {
		t.Fatalf("handler request metadata = provider %q prompt %q", start.Provider, start.Prompt)
	}
	if start.CommandPath != wantSpec.Path || start.CommandArgCount != len(wantSpec.Args) || start.Workdir != wantSpec.Workdir {
		t.Fatalf("handler command metadata = %#v, want exact command metadata", start)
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
	if result.Provider != ProviderCodex || result.Conversation != conversation {
		t.Fatalf("result request metadata = provider %q conversation %q", result.Provider, result.Conversation)
	}
	if result.Message != "hello" {
		t.Fatalf("result Message = %q, want provider-aware stream parsing", result.Message)
	}
}

func TestEnqueueCommandSupportsStopAndWait(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := NewClient(withProcessRunner(fake), WithStateDir(t.TempDir()))
	defer cleanup()

	process, err := client.EnqueueCommand(context.Background(), Request{Provider: ProviderCodex}, CommandSpec{Path: "codex", Args: []string{"app-server"}})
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

func TestEnqueueCommandUsesClientQueue(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := NewClient(
		withProcessRunner(fake),
		WithStateDir(t.TempDir()),
		WithMaxConcurrent(1),
	)
	defer cleanup()

	first, err := client.EnqueueCommand(context.Background(), Request{Provider: ProviderCodex}, CommandSpec{Path: "first"})
	if err != nil {
		t.Fatal(err)
	}
	firstSubprocess := fake.waitForProcess(t)

	second, err := client.EnqueueCommand(context.Background(), Request{Provider: ProviderCodex}, CommandSpec{Path: "second"})
	if err != nil {
		t.Fatal(err)
	}

	select {
	case subprocess := <-fake.started:
		t.Fatalf("second exact command started before a slot freed: %#v", subprocess)
	case <-time.After(50 * time.Millisecond):
	}

	firstSubprocess.finish(nil)
	if _, err := first.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	secondSubprocess := fake.waitForProcess(t)
	secondSubprocess.finish(nil)
	if _, err := second.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func waitForHandlerStarts(t *testing.T, handler *recordingProcessHandler, count int) []ProcessInfo {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		starts := handler.startsSnapshot()
		if len(starts) >= count {
			return starts
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d handler starts", count)
	return nil
}
