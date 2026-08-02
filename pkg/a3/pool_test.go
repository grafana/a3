// Test overview:
//
// System under test: Pool request scheduling over a Client.
// These tests exercise prompt queueing, max-agent enforcement, slot reclamation,
// process failure handling, prompt convenience helpers, and closed-pool behavior.
// The suite protects batch agent orchestration without depending on real provider binaries.

package a3

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

func TestPoolProcessesQueuedRequestsWithClientMaxConcurrent(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	c, cleanup := NewClient(
		WithProcessRunner(fake),
		WithStateDir(t.TempDir()),
		WithMaxConcurrent(2),
	)
	defer cleanup()

	pool, err := NewPool(c)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	processes := make([]*PoolProcess, 0, 4)
	for i := 1; i <= 4; i++ {
		process, err := pool.Enqueue(context.Background(), Request{
			Provider: ProviderClaude,
			Prompt:   fmt.Sprintf("prompt-%d", i),
		})
		if err != nil {
			t.Fatalf("enqueue %d: %v", i, err)
		}
		if got, want := process.ID(), fmt.Sprintf("a3-pool-%d", i); got != want {
			t.Fatalf("pool process ID = %q, want %q", got, want)
		}
		processes = append(processes, process)
	}

	first := fake.waitForProcess(t)
	second := fake.waitForProcess(t)
	assertNoPoolProcessStarted(t, fake, "third process started before a pool slot freed")

	finishPoolProcess(t, first)
	third := fake.waitForProcess(t)

	finishPoolProcess(t, second)
	fourth := fake.waitForProcess(t)
	assertNoPoolProcessStarted(t, fake, "extra process started after all queued work was claimed")

	finishPoolProcess(t, third)
	finishPoolProcess(t, fourth)

	got := make([]string, 0, len(processes))
	for i, process := range processes {
		result, err := process.Wait(context.Background())
		if err != nil {
			t.Fatalf("process %d wait: %v", i, err)
		}
		got = append(got, strings.TrimSpace(result.Output))
	}
	sort.Strings(got)
	want := []string{
		"done prompt-1",
		"done prompt-2",
		"done prompt-3",
		"done prompt-4",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("outputs = %#v, want %#v", got, want)
	}
}

func TestPoolReclaimsAgentAfterStartFailure(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	fake.failNext = 1
	c, cleanup := NewClient(
		WithProcessRunner(fake),
		WithStateDir(t.TempDir()),
		WithMaxConcurrent(1),
	)
	defer cleanup()

	pool, err := NewPool(c)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	failed, err := pool.Enqueue(context.Background(), Request{Provider: ProviderClaude, Prompt: "fails"})
	if err != nil {
		t.Fatal(err)
	}
	next, err := pool.Enqueue(context.Background(), Request{Provider: ProviderClaude, Prompt: "next"})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := failed.Wait(context.Background()); err == nil || !strings.Contains(err.Error(), "fake start failure") {
		t.Fatalf("failed process err = %v, want fake start failure", err)
	}

	proc := fake.waitForProcess(t)
	if got := poolPromptArg(proc.spec); got != "next" {
		t.Fatalf("next prompt = %q, want next", got)
	}
	finishPoolProcess(t, proc)

	if _, err := next.Wait(context.Background()); err != nil {
		t.Fatalf("next process wait: %v", err)
	}
}

func TestPoolRejectsWhenQueueIsFull(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	c, cleanup := NewClient(
		WithProcessRunner(fake),
		WithStateDir(t.TempDir()),
		WithMaxConcurrent(1),
	)
	defer cleanup()

	if PoolMaxQueueSize != 1000 {
		t.Fatalf("PoolMaxQueueSize = %d, want 1000", PoolMaxQueueSize)
	}

	pool, err := NewPool(c)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	first, err := pool.Enqueue(context.Background(), Request{Provider: ProviderClaude, Prompt: "active"})
	if err != nil {
		t.Fatal(err)
	}
	active := fake.waitForProcess(t)

	queuedCtx, cancelQueued := context.WithCancel(context.Background())
	for i := 0; i < PoolMaxQueueSize; i++ {
		_, err := pool.Enqueue(queuedCtx, Request{
			Provider: ProviderClaude,
			Prompt:   fmt.Sprintf("queued-%d", i),
		})
		if err != nil {
			t.Fatalf("enqueue %d: %v", i, err)
		}
	}

	_, err = pool.Enqueue(context.Background(), Request{Provider: ProviderClaude, Prompt: "overflow"})
	if !errors.Is(err, ErrPoolQueueFull) {
		t.Fatalf("overflow err = %v, want ErrPoolQueueFull", err)
	}

	cancelQueued()
	finishPoolProcess(t, active)
	if _, err := first.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestPoolCancelledQueuedProcessReturnsZeroResult(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	c, cleanup := NewClient(
		WithProcessRunner(fake),
		WithStateDir(t.TempDir()),
		WithMaxConcurrent(1),
	)
	defer cleanup()

	pool, err := NewPool(c)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	activeProcess, err := pool.Enqueue(context.Background(), Request{Provider: ProviderClaude, Prompt: "active"})
	if err != nil {
		t.Fatal(err)
	}
	active := fake.waitForProcess(t)

	ctx, cancel := context.WithCancel(context.Background())
	queuedProcess, err := pool.Enqueue(ctx, Request{Provider: ProviderClaude, Prompt: "queued"})
	if err != nil {
		t.Fatal(err)
	}
	cancel()

	finishPoolProcess(t, active)
	if _, err := activeProcess.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}

	result, err := queuedProcess.Wait(context.Background())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("queued process err = %v, want context.Canceled", err)
	}
	if !reflect.DeepEqual(result, Result{}) {
		t.Fatalf("queued process result = %#v, want zero Result", result)
	}
}

func TestPoolEnqueuePromptCopiesBaseRequest(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	c, cleanup := NewClient(
		WithProcessRunner(fake),
		WithStateDir(t.TempDir()),
		WithMaxConcurrent(1),
	)
	defer cleanup()

	pool, err := NewPool(c)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	base := Request{
		Provider:  ProviderClaude,
		Workdir:   "/work",
		ExtraArgs: []string{"--model", "test-model"},
		Env:       []string{"A=B"},
	}
	process, err := pool.EnqueuePrompt(context.Background(), base, "queued prompt")
	if err != nil {
		t.Fatal(err)
	}
	if base.Prompt != "" {
		t.Fatalf("base Prompt = %q, want unchanged empty prompt", base.Prompt)
	}

	proc := fake.waitForProcess(t)
	if got := poolPromptArg(proc.spec); got != "queued prompt" {
		t.Fatalf("prompt = %q, want queued prompt", got)
	}
	if proc.spec.Workdir != "/work" {
		t.Fatalf("Workdir = %q, want /work", proc.spec.Workdir)
	}
	if got := strings.Join(proc.spec.Env, ","); got != "A=B" {
		t.Fatalf("Env = %q, want A=B", got)
	}
	if !hasArg(proc.spec.Args, "--model") {
		t.Fatalf("Args = %#v, want --model", proc.spec.Args)
	}
	finishPoolProcess(t, proc)

	if _, err := process.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestPoolClearsConversationForIndependentProcesses(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	c, cleanup := NewClient(
		WithProcessRunner(fake),
		WithStateDir(t.TempDir()),
		WithMaxConcurrent(1),
	)
	defer cleanup()

	pool, err := NewPool(c)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	conversation := EncodeConversation(map[string]string{"claude": "existing-session"})
	process, err := pool.EnqueuePrompt(context.Background(), Request{
		Provider:     ProviderClaude,
		Conversation: conversation,
	}, "independent prompt")
	if err != nil {
		t.Fatal(err)
	}
	if got := process.Request().Conversation; got != "" {
		t.Fatalf("process Conversation = %q, want empty for independent pool work", got)
	}

	proc := fake.waitForProcess(t)
	if hasArg(proc.spec.Args, "--resume") {
		t.Fatalf("Args = %#v, want no resume flag for independent pool work", proc.spec.Args)
	}
	finishPoolProcess(t, proc)

	result, err := process.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Conversation != "" {
		t.Fatalf("result Conversation = %q, want empty", result.Conversation)
	}
}

func TestPoolRejectsInvalidAndClosedPool(t *testing.T) {
	t.Parallel()

	if _, err := NewPool(nil); err == nil {
		t.Fatal("NewPool accepted nil client")
	}

	unlimited, cleanupUnlimited := NewClient(
		WithProcessRunner(newFakeRunner()),
		WithStateDir(t.TempDir()),
		WithMaxConcurrent(0),
	)
	defer cleanupUnlimited()

	if _, err := NewPool(unlimited); err == nil {
		t.Fatal("NewPool accepted a client with unlimited concurrency")
	}

	c, cleanup := NewClient(
		WithProcessRunner(newFakeRunner()),
		WithStateDir(t.TempDir()),
		WithMaxConcurrent(1),
	)
	defer cleanup()

	pool, err := NewPool(c)
	if err != nil {
		t.Fatal(err)
	}
	pool.Close()

	_, err = pool.Enqueue(context.Background(), Request{Provider: ProviderClaude, Prompt: "after close"})
	if !errors.Is(err, ErrPoolClosed) {
		t.Fatalf("enqueue err = %v, want ErrPoolClosed", err)
	}
}

func finishPoolProcess(t *testing.T, p *fakeProcess) {
	t.Helper()
	prompt := poolPromptArg(p.spec)
	if prompt == "" {
		t.Fatalf("missing prompt arg in %#v", p.spec.Args)
	}
	p.stdout.WriteString("done " + prompt + "\n")
	p.finish(nil)
}

func poolPromptArg(spec CommandSpec) string {
	for i := 0; i < len(spec.Args)-1; i++ {
		if spec.Args[i] == "-p" {
			return spec.Args[i+1]
		}
	}
	return ""
}

func hasArg(args []string, want string) bool {
	for _, arg := range args {
		if arg == want {
			return true
		}
	}
	return false
}

func assertNoPoolProcessStarted(t *testing.T, fake *fakeRunner, msg string) {
	t.Helper()
	select {
	case proc := <-fake.started:
		t.Fatalf("%s: %#v", msg, proc)
	case <-time.After(100 * time.Millisecond):
	}
}
