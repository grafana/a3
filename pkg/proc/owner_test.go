//go:build darwin || linux

package proc

// Grafana-local patch tests; not in upstream github.com/grafana/a3.

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const helperEnv = "A3_PROC_TEST_HELPER"

// TestOwnedHelperProcess is not a test. Run with helperEnv=detach, it starts a copy
// of itself in a new session, as a CLI does for a dev server it leaves
// running, prints that copy's PID and exits.
func TestOwnedHelperProcess(t *testing.T) {
	switch os.Getenv(helperEnv) {
	case "detach":
		child := exec.Command(os.Args[0], "-test.run=^TestOwnedHelperProcess$")
		child.Env = append(os.Environ(), helperEnv+"=serve")
		child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := child.Start(); err != nil {
			os.Exit(2)
		}
		os.Stdout.WriteString(strconv.Itoa(child.Process.Pid) + "\n")
		os.Exit(0)
	case "serve":
		time.Sleep(time.Minute)
		os.Exit(0)
	}
}

func TestOwnsValue(t *testing.T) {
	tests := []struct {
		name  string
		env   []string
		owner string
		want  bool
	}{
		{name: "exact", env: []string{"A=1", OwnerEnv + "=client/conv"}, owner: "client/conv", want: true},
		{name: "below", env: []string{OwnerEnv + "=client/conv"}, owner: "client", want: true},
		{name: "sibling", env: []string{OwnerEnv + "=client/conv-2"}, owner: "client/conv", want: false},
		{name: "same prefix, other owner", env: []string{OwnerEnv + "=client2/conv"}, owner: "client", want: false},
		{name: "no marker", env: []string{"A=client"}, owner: "client", want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := ownsValue(test.env, test.owner); got != test.want {
				t.Fatalf("ownsValue(%q, %q) = %v, want %v", test.env, test.owner, got, test.want)
			}
		})
	}
}

// TestKillOwnedEndsADetachedChild covers a dev server that a CLI started in a
// session of its own: the CLI's normal exit leaves it running, KillOwned for
// another owner leaves it too, and KillOwned for its owner ends it.
func TestKillOwnedEndsADetachedChild(t *testing.T) {
	owner := "a3-proc-test-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	process, err := Start(t.Context(), Command{
		Path: os.Args[0],
		Args: []string{"-test.run=^TestOwnedHelperProcess$"},
		Env:  []string{helperEnv + "=detach", OwnerEnv + "=" + owner + "/conv"},
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(process.Stdout())
	if err != nil {
		t.Fatal(err)
	}
	if err := process.Wait(); err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatalf("helper output %q: %v", out, err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })

	if !alive(pid) {
		t.Fatal("the CLI's normal exit ended the detached child")
	}
	if err := KillOwned(owner + "/other"); err != nil {
		t.Fatal(err)
	}
	if !alive(pid) {
		t.Fatal("KillOwned ended a process of another owner")
	}
	if err := KillOwned(owner); err != nil {
		t.Fatal(err)
	}
	waitGone(t, pid)
}

func TestOwnedProcessesListsADetachedChildWithItsCommandLine(t *testing.T) {
	owner := "a3-proc-test-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	pid := startDetached(t, owner+"/conv")

	processes, err := OwnedProcesses(owner + "/conv")
	if err != nil {
		t.Fatal(err)
	}
	if len(processes) != 1 || processes[0].PID != pid || processes[0].Owner != owner+"/conv" {
		t.Fatalf("OwnedProcesses = %+v, want only %d with its mark", processes, pid)
	}
	below, err := OwnedProcesses(owner)
	if err != nil || len(below) != 1 {
		t.Fatalf("OwnedProcesses(client) = %+v, %v; want the conversation's process", below, err)
	}
	if args := strings.Join(processes[0].Args, " "); !strings.Contains(args, "-test.run=^TestOwnedHelperProcess$") {
		t.Fatalf("args = %q, want the helper's command line", args)
	}
	others, err := OwnedProcesses(owner + "/other")
	if err != nil || len(others) != 0 {
		t.Fatalf("OwnedProcesses(other) = %+v, %v; want none", others, err)
	}
}

// startDetached starts the helper as a CLI would start a dev server and
// returns the server's PID.
func startDetached(t *testing.T, owner string) int {
	t.Helper()
	process, err := Start(t.Context(), Command{
		Path: os.Args[0],
		Args: []string{"-test.run=^TestOwnedHelperProcess$"},
		Env:  []string{helperEnv + "=detach", OwnerEnv + "=" + owner},
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(process.Stdout())
	if err != nil {
		t.Fatal(err)
	}
	if err := process.Wait(); err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatalf("helper output %q: %v", out, err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	return pid
}

func TestKillOwnedNeedsAnOwner(t *testing.T) {
	if err := KillOwned(""); err == nil {
		t.Fatal("KillOwned with no owner must fail instead of matching every process")
	}
}

func alive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func waitGone(t *testing.T, pid int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for alive(pid) {
		select {
		case <-ctx.Done():
			t.Fatalf("process %d still runs", pid)
		case <-time.After(20 * time.Millisecond):
		}
	}
}
