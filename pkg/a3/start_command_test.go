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
	"io"
	"reflect"
	"testing"
	"time"
)

func TestStartCommandRunsExactSpecWithRequestMetadata(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	handler := &recordingProcessHandler{name: "exact-command"}
	client, cleanup := NewClient(
		WithProcessRunner(fake),
		WithStateDir(t.TempDir()),
		WithHandler(handler),
	)
	defer cleanup()

	conversation := EncodeConversation(map[string]string{"codex": "thread-123"})
	req := Request{
		Provider:     ProviderCodex,
		Prompt:       "request prompt metadata",
		Workdir:      "/request/workdir",
		CommandPath:  "/request/provider-command",
		Conversation: conversation,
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
	if got := fake.last.spec; !reflect.DeepEqual(got, wantSpec) {
		t.Fatalf("started spec = %#v, want exact %#v", got, wantSpec)
	}

	starts := handler.startsSnapshot()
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
	if got := fake.last.stdin.String(); got != "{\"method\":\"initialize\"}" {
		t.Fatalf("stdin = %q", got)
	}

	fake.last.stdout.WriteString(`{"method":"item/agentMessage/delta","params":{"itemId":"message-1","delta":"hello"}}` + "\n")
	fake.last.finish(nil)
	result, err := process.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Provider != ProviderCodex || result.Conversation != conversation {
		t.Fatalf("result request metadata = provider %q conversation %q", result.Provider, result.Conversation)
	}
	if result.Output != "{\"method\":\"item/agentMessage/delta\",\"params\":{\"itemId\":\"message-1\",\"delta\":\"hello\"}}\n" {
		t.Fatalf("result Output = %q, want exact command bytes", result.Output)
	}
	if result.Message != "" {
		t.Fatalf("result Message = %q, want raw exact command without stream parsing", result.Message)
	}
}

func TestCommandSpecSupportsOriginalFourFieldLiteral(t *testing.T) {
	spec := CommandSpec{"command", []string{"arg"}, []string{"KEY=value"}, "/workdir"}
	if spec.Path != "command" || spec.Workdir != "/workdir" {
		t.Fatalf("four-field CommandSpec = %#v", spec)
	}
}

func TestStartCommandPreservesExactStdioBytes(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := NewClient(
		WithProcessRunner(fake),
		WithStateDir(t.TempDir()),
	)
	defer cleanup()

	process, err := client.StartCommand(context.Background(), Request{}, CommandSpec{
		Path: "raw-command",
	})
	if err != nil {
		t.Fatal(err)
	}

	stdin := []byte("first\r\nsecond\npartial\x00final")
	if n, err := process.Input().Write(stdin); err != nil {
		t.Fatal(err)
	} else if n != len(stdin) {
		t.Fatalf("stdin write = %d bytes, want %d", n, len(stdin))
	}
	if err := process.Input().Close(); err != nil {
		t.Fatal(err)
	}
	if got := fake.last.stdin.String(); got != string(stdin) {
		t.Fatalf("stdin = %q, want exact %q", got, stdin)
	}

	stdout := "stdout\r\npartial\x00final"
	stderr := "stderr\r\npartial-final"
	fake.last.stdout.WriteString(stdout)
	fake.last.stderr.WriteString(stderr)
	fake.last.finish(nil)
	result, err := process.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Output != stdout {
		t.Fatalf("stdout = %q, want exact %q", result.Output, stdout)
	}
	if result.Stderr != stderr {
		t.Fatalf("stderr = %q, want exact %q", result.Stderr, stderr)
	}
	if result.Message != "" {
		t.Fatalf("raw Message = %q, want empty provider-neutral stream", result.Message)
	}
}

func TestStartCommandSupportsStopAndWait(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := NewClient(WithProcessRunner(fake), WithStateDir(t.TempDir()))
	defer cleanup()

	process, err := client.StartCommand(context.Background(), Request{Provider: ProviderCodex}, CommandSpec{Path: "codex", Args: []string{"app-server"}})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	go func() {
		<-subprocess.killCh
		subprocess.finish(nil)
	}()

	if err := process.Stop(true); err != nil {
		t.Fatal(err)
	}
	if !subprocess.killed {
		t.Fatal("exact-command process was not killed")
	}
	if _, err := process.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestStartCommandUsesClientConcurrencyLimit(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := NewClient(
		WithProcessRunner(fake),
		WithStateDir(t.TempDir()),
		WithMaxConcurrent(1),
	)
	defer cleanup()

	first, err := client.StartCommand(context.Background(), Request{Provider: ProviderCodex}, CommandSpec{Path: "first"})
	if err != nil {
		t.Fatal(err)
	}
	firstSubprocess := fake.waitForProcess(t)

	type startResult struct {
		process *Process
		err     error
	}
	started := make(chan startResult, 1)
	go func() {
		process, err := client.StartCommand(context.Background(), Request{Provider: ProviderCodex}, CommandSpec{Path: "second"})
		started <- startResult{process: process, err: err}
	}()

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
	secondStart := <-started
	if secondStart.err != nil {
		t.Fatal(secondStart.err)
	}
	secondSubprocess.finish(nil)
	if _, err := secondStart.process.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
}
