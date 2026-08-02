// Test overview:
//
// System under test: Unix signal handling for the transparent command
// supervisor. These subprocess tests cover signal forwarding, child-derived
// exit status, bounded force escalation, and descendant process-group cleanup.

//go:build unix

package main

import (
	"bufio"
	"bytes"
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

func TestCLISuperviseForwardsSignalsAndPreservesChildStatus(t *testing.T) {
	a3Bin := buildA3CLI(t)
	childBin := buildTestEcho(t)
	tests := []struct {
		name     string
		mode     string
		signal   syscall.Signal
		wantCode int
	}{
		{name: "handled interrupt", mode: "signal-exit", signal: syscall.SIGINT, wantCode: 42},
		{name: "handled terminate", mode: "signal-exit", signal: syscall.SIGTERM, wantCode: 43},
		{name: "default interrupt", mode: "signal-default", signal: syscall.SIGINT, wantCode: 128 + int(syscall.SIGINT)},
		{name: "default terminate", mode: "signal-default", signal: syscall.SIGTERM, wantCode: 128 + int(syscall.SIGTERM)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd, stdout, stderr := startSupervisorProcess(t, a3Bin, childBin, tt.mode)
			if got := readSupervisorLine(t, stdout); got != "ready" {
				t.Fatalf("first stdout line = %q, want ready", got)
			}
			if err := cmd.Process.Signal(tt.signal); err != nil {
				t.Fatal(err)
			}
			if got := waitExitCode(t, cmd); got != tt.wantCode {
				t.Fatalf("exit code = %d, want %d; stderr = %q", got, tt.wantCode, stderr.String())
			}
			if stderr.Len() != 0 {
				t.Fatalf("stderr = %q", stderr.String())
			}
		})
	}
}

func TestCLISuperviseEscalatesAndCleansProcessGroup(t *testing.T) {
	a3Bin := buildA3CLI(t)
	childBin := buildTestEcho(t)
	cmd, stdout, stderr := startSupervisorProcess(t, a3Bin, childBin, "spawn-ignore")

	var childPID int
	for childPID == 0 {
		line := readSupervisorLine(t, stdout)
		if strings.HasPrefix(line, "child-pid: ") {
			var err error
			childPID, err = strconv.Atoi(strings.TrimPrefix(line, "child-pid: "))
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	started := time.Now()
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if got, want := waitExitCode(t, cmd), 128+int(syscall.SIGKILL); got != want {
		t.Fatalf("exit code = %d, want forced %d; stderr = %q", got, want, stderr.String())
	}
	if elapsed := time.Since(started); elapsed > superviseStopTimeout+3*time.Second {
		t.Fatalf("signal escalation took %v, want at most %v", elapsed, superviseStopTimeout+3*time.Second)
	}
	waitForUnixProcessExit(t, childPID)
}

func startSupervisorProcess(t *testing.T, a3Bin, childBin, mode string) (*exec.Cmd, *bufio.Reader, *bytes.Buffer) {
	t.Helper()
	cmd := exec.Command(a3Bin, "supervise", "--", childBin, mode)
	cmd.Env = append(os.Environ(), "A3_STATE_DIR="+t.TempDir())
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := &bytes.Buffer{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	return cmd, bufio.NewReader(stdoutPipe), stderr
}

func readSupervisorLine(t *testing.T, stdout *bufio.Reader) string {
	t.Helper()
	type lineResult struct {
		line string
		err  error
	}
	done := make(chan lineResult, 1)
	go func() {
		line, err := stdout.ReadString('\n')
		done <- lineResult{line: line, err: err}
	}()
	select {
	case result := <-done:
		if result.err != nil {
			t.Fatalf("read supervisor output: %v", result.err)
		}
		return strings.TrimSuffix(result.line, "\n")
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for supervisor output")
	}
	return ""
}

func waitExitCode(t *testing.T, cmd *exec.Cmd) int {
	t.Helper()
	err := cmd.Wait()
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("wait supervisor: %v", err)
	}
	return exitErr.ExitCode()
}

func waitForUnixProcessExit(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		err := syscall.Kill(pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("descendant process %d still exists", pid)
}

func buildA3CLI(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
	bin := filepath.Join(t.TempDir(), "a3")
	cmd := exec.Command("go", "build", "-o", bin, "./cmd/a3")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOFLAGS=-buildvcs=false")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build a3: %v\n%s", err, out)
	}
	return bin
}
