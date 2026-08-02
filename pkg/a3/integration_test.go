// Test overview:
//
// System under test: the a3 client running real child processes through the testecho provider.
// These tests exercise successful asks, provider failures, streaming order, hang shutdown, process groups, and cleanup of spawned children.
// The suite protects the boundary between client orchestration and operating-system process behavior.

package a3

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/grafana/a3/pkg/mockproc"
)

func TestRealProcessEchoAsk(t *testing.T) {
	t.Parallel()
	bin := buildTestEcho(t)
	c, cleanup := NewClient(WithStateDir(t.TempDir()))
	defer cleanup()
	result, err := c.Ask(context.Background(), Request{Provider: ProviderTestEcho, CommandPath: bin, Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Output != "echo: hello\n" {
		t.Fatalf("output = %q", result.Output)
	}
}

func TestRealProcessErrorExit(t *testing.T) {
	t.Parallel()
	bin := buildTestEcho(t)
	c, cleanup := NewClient(WithStateDir(t.TempDir()))
	defer cleanup()
	result, err := c.Ask(context.Background(), Request{Provider: ProviderTestEcho, CommandPath: bin, ExtraArgs: []string{"error"}})
	if err == nil {
		t.Fatal("expected error")
	}
	if result.ExitCode != 7 || result.Stderr != "testecho error\n" {
		t.Fatalf("unexpected result: %#v", result)
	}
}

func TestClientAskUsesStructuredProviderCommand(t *testing.T) {
	t.Parallel()

	mockGemini, cleanup := mockproc.New("gemini")
	defer cleanup()

	mockGemini.On(
		mockproc.Flags("--prompt", "Summarize this repository."),
		mockproc.Flags("--output-format", "stream-json"),
		mockproc.Flags("--model", "gpt-5.5"),
	).Reply(`{"type":"message","role":"assistant","content":"mocked gemini","delta":true}` + "\n")

	c, clientCleanup := NewClient(WithStateDir(t.TempDir()))
	defer clientCleanup()
	result, err := c.Ask(context.Background(), Request{
		Provider:    ProviderGemini,
		CommandPath: mockGemini.Command,
		Model:       "gpt-5.5",
		Prompt:      "Summarize this repository.",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Message != "mocked gemini" {
		t.Fatalf("message = %q", result.Message)
	}
	if result.Output != `{"type":"message","role":"assistant","content":"mocked gemini","delta":true}`+"\n" {
		t.Fatalf("output = %q", result.Output)
	}

	calls, err := mockGemini.Calls()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"--prompt", "Summarize this repository.", "--output-format", "stream-json", "--model", "gpt-5.5"}
	if len(calls) != 1 || !reflect.DeepEqual(calls[0].Args, want) {
		t.Fatalf("calls = %#v, want args %#v", calls, want)
	}
}

func TestClientAskUsesPiRPCSubprocess(t *testing.T) {
	t.Parallel()

	piRPC := buildTestEcho(t)
	client, cleanup := NewClient(WithStateDir(t.TempDir()))
	defer cleanup()
	result, err := client.Ask(context.Background(), Request{
		Provider:    ProviderPi,
		CommandPath: piRPC,
		Prompt:      "Summarize this repository.",
		ExtraArgs:   []string{"--provider", "anthropic", "--model", "claude-sonnet-4-5"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.Output, `"type":"message_end"`) {
		t.Fatalf("raw output = %q, want message_end JSONL", result.Output)
	}
	if result.Message != "rpc: Summarize this repository." {
		t.Fatalf("message = %q", result.Message)
	}
	sessionID, err := result.Conversation.Get(ProviderPi)
	if err != nil {
		t.Fatal(err)
	}
	if sessionID != "test-pi-session" {
		t.Fatalf("session = %q", sessionID)
	}
}

func TestRealProcessStreamingOrder(t *testing.T) {
	t.Parallel()
	bin := buildTestEcho(t)
	c, cleanup := NewClient(WithStateDir(t.TempDir()))
	defer cleanup()
	run, err := c.Enqueue(context.Background(), Request{Provider: ProviderTestEcho, CommandPath: bin, ExtraArgs: []string{"slow"}})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for ev := range run.eventStream() {
		if ev.Type == EventStdout {
			got = append(got, ev.Data)
		}
	}
	if _, err := run.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []string{"slow-1", "slow-2", "slow-3"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("events = %#v, want %#v", got, want)
	}
}

func TestRealProcessShutdownHang(t *testing.T) {
	t.Parallel()
	bin := buildTestEcho(t)
	c, cleanup := NewClient(WithStateDir(t.TempDir()))
	defer cleanup()
	run, err := c.Enqueue(context.Background(), Request{Provider: ProviderTestEcho, CommandPath: bin, ExtraArgs: []string{"hang"}})
	if err != nil {
		t.Fatal(err)
	}
	waitForLine(t, run.eventStream(), "ready")
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := run.Stop(ctx, false); err != nil {
		t.Fatal(err)
	}
	result, err := run.Wait(context.Background())
	if !errors.Is(err, ErrStopped) {
		t.Fatalf("Wait error = %v, want ErrStopped", err)
	}
	if !strings.Contains(result.Output, "terminated\n") {
		t.Fatalf("output = %q", result.Output)
	}
}

func TestRealProcessGroupCleansSpawnedChild(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("process-group cleanup test is unix-specific")
	}
	bin := buildTestEcho(t)
	c, cleanup := NewClient(WithStateDir(t.TempDir()))
	defer cleanup()
	run, err := c.Enqueue(context.Background(), Request{Provider: ProviderTestEcho, CommandPath: bin, ExtraArgs: []string{"spawn"}})
	if err != nil {
		t.Fatal(err)
	}
	childPID := waitForChildPID(t, run.eventStream())
	waitForLine(t, run.eventStream(), "ready")
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := run.Stop(ctx, false); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if !processExists(childPID) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("child process %d still exists", childPID)
}

func TestClientCleanupKillsSpawnedChild(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("process-group cleanup test is unix-specific")
	}
	bin := buildTestEcho(t)
	c, cleanup := NewClient(WithStateDir(t.TempDir()))
	run, err := c.Enqueue(context.Background(), Request{Provider: ProviderTestEcho, CommandPath: bin, ExtraArgs: []string{"spawn"}})
	if err != nil {
		t.Fatal(err)
	}
	childPID := waitForChildPID(t, run.eventStream())
	waitForLine(t, run.eventStream(), "ready")

	if err := cleanup(); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if !processExists(childPID) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("child process %d still exists after cleanup", childPID)
}

func TestRealProcessReapsOrphanAfterExit(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("process-group cleanup test is unix-specific")
	}
	bin := buildTestEcho(t)
	c, cleanup := NewClient(WithStateDir(t.TempDir()))
	defer cleanup()
	run, err := c.Enqueue(context.Background(), Request{Provider: ProviderTestEcho, CommandPath: bin, ExtraArgs: []string{"orphan"}})
	if err != nil {
		t.Fatal(err)
	}
	childPID := waitForChildPID(t, run.eventStream())

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result, err := run.Wait(ctx)
	if err != nil {
		t.Fatalf("run.Wait returned %v; the orphaned grandchild kept stdout open", err)
	}
	if result.ExitCode != 0 {
		t.Fatalf("exit code = %d, want 0", result.ExitCode)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !processExists(childPID) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("orphaned child process %d still exists", childPID)
}

func buildTestEcho(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
	bin := filepath.Join(t.TempDir(), "a3-testecho")
	cmd := exec.Command("go", "build", "-o", bin, "./cmd/a3-testecho")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOFLAGS=-buildvcs=false")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build testecho: %v\n%s", err, out)
	}
	return bin
}

func waitForChildPID(t *testing.T, events <-chan Event) int {
	t.Helper()
	timeout := time.After(time.Second)
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				t.Fatal("events closed before child pid")
			}
			if ev.Type != EventStdout || !strings.HasPrefix(ev.Data, "child-pid: ") {
				continue
			}
			pid, err := strconv.Atoi(strings.TrimPrefix(ev.Data, "child-pid: "))
			if err != nil {
				t.Fatal(err)
			}
			return pid
		case <-timeout:
			t.Fatal("timed out waiting for child pid")
		}
	}
}

func waitForLine(t *testing.T, events <-chan Event, line string) {
	t.Helper()
	timeout := time.After(time.Second)
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				t.Fatalf("events closed before %q", line)
			}
			if ev.Type == EventStdout && ev.Data == line {
				return
			}
		case <-timeout:
			t.Fatalf("timed out waiting for %q", line)
		}
	}
}

func processExists(pid int) bool {
	err := syscall.Kill(pid, 0)
	if err == nil {
		return true
	}
	return !errors.Is(err, os.ErrProcessDone) && !errors.Is(err, syscall.ESRCH)
}
