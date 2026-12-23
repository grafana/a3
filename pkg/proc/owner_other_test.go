//go:build !darwin && !linux && !windows

package proc

import (
	"errors"
	"testing"
)

func TestUnsupportedOwnershipNeverReportsSuccess(t *testing.T) {
	if err := KillOwned("test-owner"); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("KillOwned = %v, want ErrUnsupported", err)
	}
	if _, err := OwnedProcesses("test-owner"); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("OwnedProcesses = %v, want ErrUnsupported", err)
	}
	if _, err := Descendants(123); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("Descendants = %v, want ErrUnsupported", err)
	}
	if err := KillRefs([]ProcessRef{{PID: 123, Start: 1}}); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("KillRefs = %v, want ErrUnsupported", err)
	}
}
