package proc

import (
	"encoding/binary"
	"errors"
	"reflect"
	"syscall"
	"testing"
)

// This scan uses synthetic procargs2-shaped buffers, so the hidden-environment
// contract can also run on Linux with explicitly named Go files.
func TestDarwinOwnershipScanReportsIncompleteInspection(t *testing.T) {
	marked := darwinArgs("tool", []string{OwnerEnv + "=client/turn"})
	unrelated := darwinArgs("other", []string{OwnerEnv + "=other/turn"})
	for _, test := range []struct {
		name        string
		buf         []byte
		readErr     error
		unsupported bool
	}{
		{name: "hidden environment", buf: darwinArgs("/bin/sleep", nil), unsupported: true},
		{name: "unreadable environment", readErr: syscall.EPERM, unsupported: true},
		{name: "malformed buffer", buf: []byte{1}, unsupported: true},
		{name: "exited process", readErr: syscall.ESRCH},
		{name: "readable unrelated", buf: unrelated},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := scanDarwinOwnedProcesses("client", []int{101, 102}, func(pid int) ([]byte, error) {
				if pid == 101 {
					return marked, nil
				}
				return test.buf, test.readErr
			})
			want := []OwnedProcess{{PID: 101, Owner: "client/turn", Args: []string{"tool"}}}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("owned = %+v, want %+v; unproven PID must never be selected", got, want)
			}
			if errors.Is(err, errors.ErrUnsupported) != test.unsupported {
				t.Fatalf("scan error = %v, want unsupported=%v", err, test.unsupported)
			}
			if test.readErr != nil && test.unsupported && !errors.Is(err, test.readErr) {
				t.Fatalf("scan error %v lost inspection error %v", err, test.readErr)
			}
		})
	}
}

func darwinArgs(arg string, env []string) []byte {
	buf := binary.LittleEndian.AppendUint32(nil, 1)
	buf = append(buf, []byte(arg+"\x00\x00"+arg+"\x00")...)
	for _, entry := range env {
		buf = append(buf, []byte(entry+"\x00")...)
	}
	return append(buf, 0)
}
