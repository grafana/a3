//go:build darwin || linux

package proc

import (
	"errors"
	"syscall"
)

// Descendants lists the running processes below pid, such as the commands a
// CLI started in process groups of their own. A CLI that a stop ends leaves
// them running under init, where only this list still finds them.
func Descendants(pid int) ([]ProcessRef, error) {
	table, err := processTable()
	return descendantsOf(table, pid), err
}

// KillRefs sends SIGKILL to each listed process that still runs with the
// same start time. Processes that ended meanwhile are skipped.
func KillRefs(refs []ProcessRef) error {
	if len(refs) == 0 {
		return nil
	}
	table, err := processTable()
	if err != nil {
		return err
	}
	running := make(map[ProcessRef]bool, len(table))
	for _, entry := range table {
		running[entry.ref] = true
	}
	var killErr error
	for _, ref := range refs {
		if !running[ref] {
			continue
		}
		if err := syscall.Kill(ref.PID, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			killErr = errors.Join(killErr, err)
		}
	}
	return killErr
}
