//go:build darwin || linux

package proc

import (
	"errors"
	"os"
	"syscall"
)

// KillOwned sends SIGKILL to every process of the current user whose OwnerEnv
// value is owner or starts with owner + "/". Owner values form a path, so a
// prefix selects everything below it. Processes that end meanwhile, or that
// this user cannot read on Linux, are skipped. On macOS an unreadable or
// hidden environment returns errors.ErrUnsupported alongside any cleanup of
// proven owner matches; unproven processes are never killed. Windows uses
// retained a3 Job Objects; other platforms return an error matching
// errors.ErrUnsupported.
func KillOwned(owner string) error {
	processes, err := OwnedProcesses(owner)
	return killOwned(processes, err)
}

// killOwned preserves incomplete-inspection errors while ending proven matches.
func killOwned(processes []OwnedProcess, err error) error {
	var killErr error
	for _, process := range processes {
		if err := syscall.Kill(process.PID, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			killErr = errors.Join(killErr, err)
		}
	}
	return errors.Join(err, killErr)
}

// OwnedProcesses lists the processes of the current user, other than this
// one, whose OwnerEnv value is owner or starts with owner + "/". Windows lists
// a3 Job members instead; unsupported platforms return errors.ErrUnsupported.
// On macOS, results may be partial with errors.ErrUnsupported when the system
// hides an environment and ownership cannot be established.
func OwnedProcesses(owner string) ([]OwnedProcess, error) {
	if owner == "" {
		return nil, errors.New("proc: empty process owner")
	}
	all, err := ownedProcesses(owner)
	owned := all[:0]
	for _, process := range all {
		if process.PID != os.Getpid() {
			owned = append(owned, process)
		}
	}
	return owned, err
}
