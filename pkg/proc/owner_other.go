//go:build !darwin && !linux

package proc

// KillOwned does nothing where reading another process's environment is not
// supported, so those processes keep running, as before the patch.
func KillOwned(string) error {
	return nil
}

// OwnedProcesses finds no process where reading another process's
// environment is not supported.
func OwnedProcesses(string) ([]OwnedProcess, error) {
	return nil, nil
}

// Descendants finds no process where the process table is not read.
func Descendants(int) ([]ProcessRef, error) {
	return nil, nil
}

// KillRefs does nothing where the process table is not read.
func KillRefs([]ProcessRef) error {
	return nil
}

// Unmarked finds no process here: the system shows the environment of the
// current user's processes, so OwnedProcesses reads their marks.
func Unmarked(int) (UnmarkedProcess, bool) {
	return UnmarkedProcess{}, false
}
