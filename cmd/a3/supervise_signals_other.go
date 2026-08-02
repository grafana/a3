//go:build !unix && !windows

package main

import (
	"os"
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

func superviseExpectedPipeError(error) bool {
	return false
}
