package a3

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestRealProcessEchoAsk(t *testing.T) {
	bin := buildTestEcho(t)
	t.Setenv("A3_TESTECHO_BIN", bin)
	c := NewClient(WithStateDir(t.TempDir()))
	result, err := c.Ask(context.Background(), Request{Provider: ProviderTestEcho, Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Output != "echo: hello\n" {
		t.Fatalf("output = %q", result.Output)
	}
}

func TestRealProcessErrorExit(t *testing.T) {
	bin := buildTestEcho(t)
	t.Setenv("A3_TESTECHO_BIN", bin)
	c := NewClient(WithStateDir(t.TempDir()))
	result, err := c.Ask(context.Background(), Request{Provider: ProviderTestEcho, TestEchoMode: "error"})
	if err == nil {
		t.Fatal("expected error")
	}
	if result.ExitCode != 7 || result.Stderr != "testecho error\n" {
		t.Fatalf("unexpected result: %#v", result)
	}
}

func TestRealProcessStreamingOrder(t *testing.T) {
	bin := buildTestEcho(t)
	t.Setenv("A3_TESTECHO_BIN", bin)
	c := NewClient(WithStateDir(t.TempDir()))
	run, err := c.Start(context.Background(), Request{Provider: ProviderTestEcho, TestEchoMode: "slow"})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for ev := range run.Events() {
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
	bin := buildTestEcho(t)
	t.Setenv("A3_TESTECHO_BIN", bin)
	c := NewClient(WithStateDir(t.TempDir()))
	run, err := c.Start(context.Background(), Request{Provider: ProviderTestEcho, TestEchoMode: "hang"})
	if err != nil {
		t.Fatal(err)
	}
	waitForLine(t, run.Events(), "ready")
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := run.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	result, err := run.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.Output, "terminated\n") {
		t.Fatalf("output = %q", result.Output)
	}
}

func TestRealProcessGroupCleansSpawnedChild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("process-group cleanup test is unix-specific")
	}
	bin := buildTestEcho(t)
	t.Setenv("A3_TESTECHO_BIN", bin)
	c := NewClient(WithStateDir(t.TempDir()))
	run, err := c.Start(context.Background(), Request{Provider: ProviderTestEcho, TestEchoMode: "spawn"})
	if err != nil {
		t.Fatal(err)
	}
	childPID := waitForChildPID(t, run.Events())
	waitForLine(t, run.Events(), "ready")
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := run.Shutdown(ctx); err != nil {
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
