//go:build windows

package main

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

func superviseSignals() []os.Signal {
	return []os.Signal{os.Interrupt}
}

func superviseTerminationSignal() os.Signal {
	return os.Interrupt
}

func superviseSignalExitCode(error) (int, bool) {
	return 0, false
}

func superviseExpectedPipeError(err error) bool {
	return errors.Is(err, windows.ERROR_BROKEN_PIPE) || errors.Is(err, windows.ERROR_NO_DATA)
}
