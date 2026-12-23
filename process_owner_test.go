//go:build darwin || linux

package a3

// Grafana-local patch tests; not in upstream github.com/grafana/a3.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const ownerHelperEnv = "A3_OWNER_TEST_HELPER"

// TestOwnerHelperProcess is not a test. It plays a CLI that starts a dev
// server in a session of its own, writes the server's PID to the file in
// A3_OWNER_TEST_PID_FILE, and then exits, or with "hold" keeps running.
// "hold-unmarked" starts the server without the owner mark, as Codex runs a
// command after an approval.
func TestOwnerHelperProcess(t *testing.T) {
	mode := os.Getenv(ownerHelperEnv)
	switch mode {
	case "exit", "exit-pipes", "exit-writing-pipes", "exit-system", "hold", "hold-unmarked", "hold-pipes", "hold-unmarked-pipes":
		child := exec.Command(os.Args[0], "-test.run=^TestOwnerHelperProcess$")
		if mode == "exit-system" {
			child = exec.Command("/bin/sleep", "30")
		}
		childMode := "serve"
		if mode == "exit-writing-pipes" {
			childMode = "serve-writing"
		}
		child.Env = append(os.Environ(), ownerHelperEnv+"="+childMode)
		if strings.Contains(mode, "unmarked") {
			child.Env = withoutOwnerMark(child.Env)
		}
		if strings.HasSuffix(mode, "-pipes") {
			child.Stdout = os.Stdout
			child.Stderr = os.Stderr
		}
		child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := child.Start(); err != nil {
			os.Exit(2)
		}
		if err := os.WriteFile(os.Getenv("A3_OWNER_TEST_PID_FILE"), []byte(strconv.Itoa(child.Process.Pid)), 0o600); err != nil {
			os.Exit(2)
		}
		if mode == "exit-pipes" {
			if _, err := fmt.Fprintln(os.Stdout, "final stdout"); err != nil {
				os.Exit(2)
			}
			if _, err := fmt.Fprintln(os.Stderr, "final stderr"); err != nil {
				os.Exit(2)
			}
		}
		if !strings.HasPrefix(mode, "exit") {
			time.Sleep(time.Minute)
		}
		os.Exit(0)
	case "serve-writing":
		for {
			if _, err := fmt.Fprintln(os.Stdout, "server output"); err != nil {
				os.Exit(3)
			}
			if _, err := fmt.Fprintln(os.Stderr, "server error"); err != nil {
				os.Exit(3)
			}
			time.Sleep(5 * time.Millisecond)
		}
	case "serve":
		time.Sleep(time.Minute)
		os.Exit(0)
	}
}

func startOwnerHelper(t *testing.T, client *Client, mode string) (*Conversation, int) {
	t.Helper()
	return startOwnerHelperWith(t, t.Context(), client, mode)
}

func startOwnerHelperWith(t *testing.T, ctx context.Context, client *Client, mode string) (*Conversation, int) {
	t.Helper()
	pidFile := filepath.Join(t.TempDir(), "pid")
	conversation, err := client.StartCommand(ctx, Request{Provider: TestEcho}, CommandSpec{
		Path: os.Args[0],
		Args: []string{"-test.run=^TestOwnerHelperProcess$"},
		Env:  []string{ownerHelperEnv + "=" + mode, "A3_OWNER_TEST_PID_FILE=" + pidFile},
	})
	if err != nil {
		t.Fatal(err)
	}
	var pid int
	waitFor(t, func() bool {
		data, err := os.ReadFile(pidFile)
		if err != nil {
			return false
		}
		pid, err = strconv.Atoi(strings.TrimSpace(string(data)))
		return err == nil
	}, "the helper never wrote its server's PID")
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	return conversation, pid
}

func TestCloseEndsProcessesThatFinishedConversationsLeft(t *testing.T) {
	unrelated := exec.Command(os.Args[0], "-test.run=^TestOwnerHelperProcess$")
	unrelated.Env = append(os.Environ(), ownerHelperEnv+"=serve")
	if err := unrelated.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := unrelated.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			t.Error(err)
		}
		var exitErr *exec.ExitError
		if err := unrelated.Wait(); err != nil && !errors.As(err, &exitErr) {
			t.Error(err)
		}
	})
	client := New()
	conversation, server := startOwnerHelper(t, client, "exit")
	if _, err := conversation.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !processAlive(server) {
		t.Fatal("a normal turn end must leave the detached server running")
	}

	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return !processAlive(server) }, "Close left the detached server running")
	if !processAlive(unrelated.Process.Pid) {
		t.Error("Close ended an unrelated process")
	}
	if err := client.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}

}

func TestStopEndsOnlyItsOwnDetachedProcesses(t *testing.T) {
	client := New()
	t.Cleanup(func() { _ = client.Close() })
	finished, kept := startOwnerHelper(t, client, "exit")
	if _, err := finished.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	stopped, server := startOwnerHelper(t, client, "hold")

	if err := stopped.Stop(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if _, err := stopped.Wait(t.Context()); !errors.Is(err, ErrStopped) {
		t.Fatalf("Wait after Stop = %v, want ErrStopped", err)
	}
	waitFor(t, func() bool { return !processAlive(server) }, "Stop left the turn's detached server running")
	if !processAlive(kept) {
		t.Fatal("Stop ended a process that another conversation left running")
	}
}

func TestStopEndsDetachedChildrenHoldingCapturePipes(t *testing.T) {
	for _, mode := range []string{"hold-pipes", "hold-unmarked-pipes"} {
		for _, force := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/force=%v", mode, force), func(t *testing.T) {
				client := New()
				t.Cleanup(func() {
					if err := client.Close(); err != nil {
						t.Error(err)
					}
				})
				finished, kept := startOwnerHelper(t, client, "exit")
				if _, err := finished.Wait(t.Context()); err != nil {
					t.Fatal(err)
				}
				stopped, server := startOwnerHelper(t, client, mode)
				ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
				defer cancel()
				if err := stopped.Stop(ctx, force); err != nil {
					t.Fatalf("Stop with a detached child holding capture pipes: %v", err)
				}
				if _, err := stopped.Wait(ctx); !errors.Is(err, ErrStopped) {
					t.Fatalf("Wait after Stop = %v, want ErrStopped", err)
				}
				waitFor(t, func() bool { return !processAlive(server) }, "Stop left the detached child running")
				if !processAlive(kept) {
					t.Fatal("Stop ended another conversation's detached child")
				}
			})
		}
	}
}

func TestStopEndsAChildThatHasNoOwnerMark(t *testing.T) {
	client := New()
	t.Cleanup(func() { _ = client.Close() })
	stopped, server := startOwnerHelper(t, client, "hold-unmarked")

	if err := stopped.Stop(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if _, err := stopped.Wait(t.Context()); !errors.Is(err, ErrStopped) {
		t.Fatalf("Wait after Stop = %v, want ErrStopped", err)
	}
	waitFor(t, func() bool { return !processAlive(server) }, "Stop left the CLI's unmarked child running")
}

// A caller that cancels its context, as Desktop does for each turn when it
// quits, ends the CLI's unmarked child too.
func TestCanceledContextEndsAChildThatHasNoOwnerMark(t *testing.T) {
	client := New()
	t.Cleanup(func() { _ = client.Close() })
	ctx, cancel := context.WithCancel(t.Context())
	stopped, server := startOwnerHelperWith(t, ctx, client, "hold-unmarked")

	cancel()
	_, _ = stopped.Wait(t.Context())
	waitFor(t, func() bool { return !processAlive(server) }, "a canceled context left the CLI's unmarked child running")
}

func withoutOwnerMark(env []string) []string {
	kept := env[:0:0]
	for _, entry := range env {
		if !strings.HasPrefix(entry, "A3_PROCESS_OWNER=") {
			kept = append(kept, entry)
		}
	}
	return kept
}

func processAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func waitFor(t *testing.T, done func() bool, message string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for !done() {
		select {
		case <-ctx.Done():
			t.Fatal(message)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func TestNormalExitWithDetachedCapturePipesCompletes(t *testing.T) {
	client := New()
	// Registered before the helper cleanup, so a failed assertion kills the
	// retained writer before Close waits for capture.
	t.Cleanup(func() {
		if err := client.Close(); err != nil {
			t.Error(err)
		}
	})
	conversation, server := startOwnerHelper(t, client, "exit-pipes")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	result, err := conversation.Wait(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if result.Output != "final stdout\n" || result.Stderr != "final stderr\n" {
		t.Fatalf("final output lost: stdout=%q stderr=%q", result.Output, result.Stderr)
	}
	if !processAlive(server) {
		t.Fatal("normal exit should preserve detached server until Close")
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return !processAlive(server) }, "Close left detached server alive")
}

func TestNormalExitPreservesWritingDescendantUntilClose(t *testing.T) {
	client := New()
	t.Cleanup(func() {
		if err := client.Close(); err != nil {
			t.Error(err)
		}
	})
	conversation, server := startOwnerHelper(t, client, "exit-writing-pipes")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	result, err := conversation.Wait(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.Output, "server output") || !strings.Contains(result.Stderr, "server error") {
		t.Fatal("descendant did not write to both inherited pipes")
	}
	time.Sleep(100 * time.Millisecond)
	conversation.mu.Lock()
	lateOutput := conversation.stdout.Len()
	conversation.mu.Unlock()
	if lateOutput != 0 {
		t.Fatal("late output retained after turn completion")
	}
	if !processAlive(server) {
		t.Fatal("writing descendant died after normal turn completion")
	}
	again, err := conversation.Wait(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if result.Output != again.Output || result.Stderr != again.Stderr {
		t.Fatal("late descendant output changed completed result")
	}
	client.mu.Lock()
	var drains []<-chan struct{}
	for capture := range client.captures {
		drains = append(drains, capture.done)
	}
	client.mu.Unlock()
	if len(drains) == 0 {
		t.Fatal("no retained capture for the writing descendant")
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return !processAlive(server) }, "Close left writing descendant alive")
	for _, done := range drains {
		select {
		case <-done:
		default:
			t.Fatal("Close left a capture drainer running")
		}
	}
	client.mu.Lock()
	retained := len(client.captures)
	client.mu.Unlock()
	if retained != 0 {
		t.Fatal("Close retained capture resources")
	}
}
