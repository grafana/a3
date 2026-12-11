package proc

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"syscall"
)

func scanDarwinOwnedProcesses(owner string, pids []int, readArgs func(int) ([]byte, error)) ([]OwnedProcess, error) {
	var scanErr error
	var owned []OwnedProcess
	for _, pid := range pids {
		if pid <= 0 {
			continue
		}
		buf, err := readArgs(pid)
		if errors.Is(err, syscall.ESRCH) {
			continue // The process exited during the scan.
		}
		if err != nil {
			scanErr = errors.Join(scanErr, fmt.Errorf("proc: inspect environment of PID %d: %w", pid, errors.Join(errors.ErrUnsupported, err)))
			continue
		}
		args, env := procargs(buf)
		if len(env) == 0 {
			// Hidden and genuinely empty environments are indistinguishable. Neither
			// proves ownership; never include this PID in the kill candidates.
			scanErr = errors.Join(scanErr, fmt.Errorf("proc: ownership of PID %d cannot be inspected: %w", pid, errors.ErrUnsupported))
			continue
		}
		if value, ok := ownerValue(env, owner); ok {
			owned = append(owned, OwnedProcess{PID: pid, Owner: value, Args: args})
		}
	}
	return owned, scanErr
}

// procargsEnv reads the environment from a kern.procargs2 buffer.
func procargsEnv(buf []byte) []string {
	_, env := procargs(buf)
	return env
}

// procargs reads a kern.procargs2 buffer: the argument count, the executable
// path, NUL padding, the arguments, and then the environment, each entry
// ending in NUL, until an empty entry.
func procargs(buf []byte) (args, env []string) {
	if len(buf) < 4 {
		return nil, nil
	}
	argc := int(binary.LittleEndian.Uint32(buf))
	rest := buf[4:]
	end := bytes.IndexByte(rest, 0)
	if end < 0 {
		return nil, nil
	}
	rest = bytes.TrimLeft(rest[end:], "\x00")
	for range argc {
		end := bytes.IndexByte(rest, 0)
		if end < 0 {
			return nil, nil
		}
		args = append(args, string(rest[:end]))
		rest = rest[end+1:]
	}
	for len(rest) > 0 {
		end := bytes.IndexByte(rest, 0)
		if end <= 0 {
			break
		}
		env = append(env, string(rest[:end]))
		rest = rest[end+1:]
	}
	return args, env
}
