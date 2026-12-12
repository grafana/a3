package proc

import (
	"bytes"
	"encoding/binary"
)

func scanDarwinOwnedProcesses(owner string, pids []int, readArgs func(int) ([]byte, error)) ([]OwnedProcess, error) {
	var owned []OwnedProcess
	for _, pid := range pids {
		if pid <= 0 {
			continue
		}
		buf, err := readArgs(pid)
		// Uninspectable processes cannot establish ownership. In particular,
		// macOS hides environments of unrelated system executables routinely.
		if err != nil {
			continue
		}
		args, env := procargs(buf)
		if value, ok := ownerValue(env, owner); ok {
			owned = append(owned, OwnedProcess{PID: pid, Owner: value, Args: args})
		}
	}
	return owned, nil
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
