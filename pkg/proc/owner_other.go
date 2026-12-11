//go:build !darwin && !linux && !windows

package proc

import (
	"errors"
	"fmt"
)

// KillOwned cannot guarantee owner cleanup on this platform.
func KillOwned(string) error {
	return fmt.Errorf("proc: owner cleanup: %w", errors.ErrUnsupported)
}

// OwnedProcesses cannot inspect ownership on this platform.
func OwnedProcesses(string) ([]OwnedProcess, error) {
	return nil, fmt.Errorf("proc: owner inspection: %w", errors.ErrUnsupported)
}

// Descendants cannot inspect descendant identity on this platform.
func Descendants(int) ([]ProcessRef, error) {
	return nil, fmt.Errorf("proc: descendant inspection: %w", errors.ErrUnsupported)
}

// KillRefs cannot safely terminate process identities on this platform.
func KillRefs([]ProcessRef) error {
	return fmt.Errorf("proc: process identity cleanup: %w", errors.ErrUnsupported)
}

// Unmarked is a macOS-specific fallback; it is unavailable on this platform.
func Unmarked(int) (UnmarkedProcess, bool) {
	return UnmarkedProcess{}, false
}
