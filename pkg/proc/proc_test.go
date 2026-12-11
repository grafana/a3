// Test overview:
//
// System under test: the proc process runner and process abstraction.
// These tests exercise pipes, workdirs, environment, unread output, exit codes, process groups, context cancellation, and RunnerFunc.
// The suite protects low-level child process semantics that higher-level a3 orchestration depends on.

package proc

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestStartProcessWithPipes(t *testing.T) {
	t.Parallel()

	proc, err := Start(context.Background(), helperCommand("echo"))
	if err != nil {
		t.Fatal(err)
	}

	if _, err := proc.Stdin().Write([]byte("hello\n")); err != nil {
		t.Fatal(err)
	}
	if err := proc.Stdin().Close(); err != nil {
		t.Fatal(err)
	}

	out, err := io.ReadAll(proc.Stdout())
	if err != nil {
		t.Fatal(err)
	}
	if err := proc.Wait(); err != nil {
		t.Fatal(err)
	}
	if string(out) != "echo: hello\n" {
		t.Fatalf("stdout = %q", out)
	}
}

func TestStartAppliesWorkdirAndEnvironment(t *testing.T) {
	t.Parallel()

	workdir := t.TempDir()
	proc, err := Start(context.Background(), Command{
		Path:    os.Args[0],
		Args:    helperArgs("envwd"),
		Env:     []string{"CESS_HELPER_PROCESS=1", "CESS_TEST_VALUE=from-env"},
		Workdir: workdir,
	})
	if err != nil {
		t.Fatal(err)
	}

	out, err := io.ReadAll(proc.Stdout())
	if err != nil {
		t.Fatal(err)
	}
	if err := proc.Wait(); err != nil {
		t.Fatal(err)
	}

	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 2 {
		t.Fatalf("stdout = %q", out)
	}
	// macOS exposes the same temporary directory through both /var and
	// /private/var. Compare resolved paths so the assertion checks the
	// working directory rather than that presentation detail.
	actualWorkdir, err := filepath.EvalSymlinks(lines[0])
	if err != nil {
		t.Fatalf("resolve workdir %q: %v", lines[0], err)
	}
	wantWorkdir, err := filepath.EvalSymlinks(workdir)
	if err != nil {
		t.Fatalf("resolve expected workdir %q: %v", workdir, err)
	}
	if filepath.Clean(actualWorkdir) != filepath.Clean(wantWorkdir) {
		t.Fatalf("workdir = %q, want %q", lines[0], workdir)
	}
	if lines[1] != "from-env" {
		t.Fatalf("env = %q", lines[1])
	}
}

func TestWaitLeavesUnreadOutputAvailable(t *testing.T) {
	t.Parallel()

	proc, err := Start(context.Background(), helperCommand("output"))
	if err != nil {
		t.Fatal(err)
	}
	if err := proc.Wait(); err != nil {
		t.Fatal(err)
	}

	stdout, err := io.ReadAll(proc.Stdout())
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := io.ReadAll(proc.Stderr())
	if err != nil {
		t.Fatal(err)
	}
	if string(stdout) != "helper stdout\n" || string(stderr) != "helper stderr\n" {
		t.Fatalf("stdout=%q stderr=%q", stdout, stderr)
	}
}

func TestExitCode(t *testing.T) {
	t.Parallel()

	proc, err := Start(context.Background(), helperCommand("error"))
	if err != nil {
		t.Fatal(err)
	}
	err = proc.Wait()
	if err == nil {
		t.Fatal("expected error")
	}
	if got := ExitCode(err); got != 7 {
		t.Fatalf("ExitCode = %d, want 7", got)
	}
	if got := ExitCode(nil); got != 0 {
		t.Fatalf("ExitCode(nil) = %d, want 0", got)
	}
	if got := ExitCode(errors.New("boom")); got != -1 {
		t.Fatalf("ExitCode(other) = %d, want -1", got)
	}
}

func TestStartSignalsProcessGroup(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("process groups are not supported on windows")
	}

	proc, err := Start(context.Background(), helperCommand("spawn"))
	if err != nil {
		t.Fatal(err)
	}

	childPID := waitForChildPID(t, proc.Stdout())
	if proc.PID() == 0 || proc.PGID() == 0 {
		t.Fatalf("missing process ids: pid=%d pgid=%d", proc.PID(), proc.PGID())
	}

	if err := proc.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := proc.Wait(); err != nil {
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

func TestStartContextCancellationKillsProcessGroup(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("process groups are not supported on windows")
	}

	ctx, cancel := context.WithCancel(context.Background())
	proc, err := Start(ctx, helperCommand("spawn"))
	if err != nil {
		t.Fatal(err)
	}

	childPID := waitForChildPID(t, proc.Stdout())
	cancel()
	_ = proc.Wait()

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if !processExists(childPID) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("child process %d still exists", childPID)
}

func TestWaitReapsOrphanedProcessGroup(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("process groups are not supported on windows")
	}

	proc, err := Start(context.Background(), helperCommand("orphan"))
	if err != nil {
		t.Fatal(err)
	}

	// The orphan helper spawns a child that inherits stdout and then exits. The
	// child keeps the write end open, so reading stdout only reaches EOF once
	// Wait reaps the leftover process group.
	type readResult struct {
		data []byte
		err  error
	}
	readCh := make(chan readResult, 1)
	go func() {
		data, err := io.ReadAll(proc.Stdout())
		readCh <- readResult{data: data, err: err}
	}()

	if err := proc.Wait(); err != nil {
		t.Fatalf("Wait: %v", err)
	}

	var childPID int
	select {
	case res := <-readCh:
		if res.err != nil {
			t.Fatalf("read stdout: %v", res.err)
		}
		childPID = parseChildPID(t, res.data)
	case <-time.After(5 * time.Second):
		t.Fatal("stdout did not reach EOF; orphaned process group was not reaped")
	}

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if !processExists(childPID) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("orphaned child process %d still exists", childPID)
}

func TestRunnerFunc(t *testing.T) {
	t.Parallel()

	var runner Runner = RunnerFunc(func(_ context.Context, spec Command) (Process, error) {
		if spec.Path != "gh" {
			t.Fatalf("Path = %q, want gh", spec.Path)
		}
		return nil, errors.New("stop")
	})

	_, err := runner.Start(context.Background(), Command{Path: "gh"})
	if err == nil || err.Error() != "stop" {
		t.Fatalf("error = %v, want stop", err)
	}
}

func helperCommand(mode string) Command {
	return Command{
		Path: os.Args[0],
		Args: helperArgs(mode),
		Env:  []string{"CESS_HELPER_PROCESS=1"},
	}
}

func helperArgs(mode string) []string {
	return []string{"-test.run=TestHelperProcess", "--", mode}
}

func TestHelperProcess(t *testing.T) {
	if os.Getenv("CESS_HELPER_PROCESS") != "1" {
		return
	}

	mode := os.Args[len(os.Args)-1]
	switch mode {
	case "echo":
		sc := bufio.NewScanner(os.Stdin)
		for sc.Scan() {
			fmt.Printf("echo: %s\n", sc.Text())
		}
	case "envwd":
		wd, err := os.Getwd()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(wd)
		fmt.Println(os.Getenv("CESS_TEST_VALUE"))
	case "output":
		fmt.Fprintln(os.Stdout, "helper stdout")
		fmt.Fprintln(os.Stderr, "helper stderr")
	case "error":
		fmt.Fprintln(os.Stderr, "helper error")
		os.Exit(7)
	case "hang":
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
		fmt.Println("ready")
		<-sig
	case "spawn":
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
		cmd := exec.Command(os.Args[0], helperArgs("hang")...)
		cmd.Env = append(os.Environ(), "CESS_HELPER_PROCESS=1")
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Printf("child-pid: %d\n", cmd.Process.Pid)
		<-sig
	case "orphan":
		cmd := exec.Command(os.Args[0], helperArgs("hang")...)
		cmd.Env = append(os.Environ(), "CESS_HELPER_PROCESS=1")
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Printf("child-pid: %d\n", cmd.Process.Pid)
	default:
		fmt.Fprintf(os.Stderr, "unknown helper mode %q\n", mode)
		os.Exit(2)
	}
	os.Exit(0)
}

func waitForChildPID(t *testing.T, stdout io.Reader) int {
	t.Helper()

	lineCh := make(chan string, 16)
	go func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			lineCh <- sc.Text()
		}
		close(lineCh)
	}()

	timeout := time.After(time.Second)
	for {
		select {
		case line, ok := <-lineCh:
			if !ok {
				t.Fatal("stdout closed before child pid")
			}
			if !strings.HasPrefix(line, "child-pid: ") {
				continue
			}
			pid, err := strconv.Atoi(strings.TrimPrefix(line, "child-pid: "))
			if err != nil {
				t.Fatal(err)
			}
			return pid
		case <-timeout:
			t.Fatal("timed out waiting for child pid")
		}
	}
}

func parseChildPID(t *testing.T, out []byte) int {
	t.Helper()
	for _, line := range strings.Split(string(out), "\n") {
		if !strings.HasPrefix(line, "child-pid: ") {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimPrefix(line, "child-pid: "))
		if err != nil {
			t.Fatal(err)
		}
		return pid
	}
	t.Fatalf("no child-pid line in output %q", out)
	return 0
}

func processExists(pid int) bool {
	process, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = process.Signal(syscall.Signal(0))
	if err == nil {
		return true
	}
	return !errors.Is(err, os.ErrProcessDone) && !errors.Is(err, syscall.ESRCH)
}
