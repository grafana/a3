//go:build unix

package main

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

func superviseSignals() []os.Signal {
	return []os.Signal{os.Interrupt, syscall.SIGTERM}
}

func superviseTerminationSignal() os.Signal {
	return syscall.SIGTERM
}

func superviseSignalExitCode(err error) (int, bool) {
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return 0, false
	}
	status, ok := exitErr.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() {
		return 0, false
	}
	return 128 + int(status.Signal()), true
}

func superviseExpectedPipeError(err error) bool {
	return errors.Is(err, syscall.EPIPE)
}
