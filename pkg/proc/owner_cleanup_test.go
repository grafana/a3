//go:build darwin || linux

package proc

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func TestKillOwnedCleansProvenMatchesAfterScanError(t *testing.T) {
	start := func() *exec.Cmd {
		cmd := exec.Command(os.Args[0], "-test.run=^TestOwnedHelperProcess$")
		cmd.Env = append(os.Environ(), helperEnv+"=serve")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		return cmd
	}
	owned, unrelated := start(), start()
	// An incomplete scan returns only proven matches plus an error. Cleanup
	// must still attempt those matches and must retain the inspection error.
	scanErr := errors.Join(errors.ErrUnsupported, syscall.EPERM)
	err := killOwned([]OwnedProcess{{PID: owned.Process.Pid, Owner: "client/turn"}}, scanErr)
	if !errors.Is(err, errors.ErrUnsupported) || !errors.Is(err, syscall.EPERM) {
		t.Fatalf("cleanup error = %v, want original incomplete-inspection error", err)
	}
	done := make(chan error, 1)
	go func() { done <- owned.Wait() }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("cleanup did not kill proven owned child")
		}
	case <-time.After(2 * time.Second):
		// Reap before failing so the cleanup callback never races Wait.
		_ = owned.Process.Kill()
		<-done
		t.Fatal("cleanup skipped proven owned child after scan error")
	}
	if status, ok := owned.ProcessState.Sys().(syscall.WaitStatus); !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
		t.Fatalf("owned child state = %v, want SIGKILL", owned.ProcessState)
	}
	if err := unrelated.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("cleanup affected unrelated child: %v", err)
	}
}
