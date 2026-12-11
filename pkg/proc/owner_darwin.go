package proc

import (
	"bytes"
	"encoding/binary"
	"os"

	"golang.org/x/sys/unix"
)

func ownedProcesses(owner string) ([]OwnedProcess, error) {
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.uid", os.Getuid())
	if err != nil {
		return nil, err
	}
	needle := []byte(OwnerEnv + "=" + owner)
	var owned []OwnedProcess
	for _, info := range procs {
		pid := int(info.Proc.P_pid)
		if pid <= 0 {
			continue
		}
		buf, err := unix.SysctlRaw("kern.procargs2", pid)
		if err != nil {
			continue
		}
		// Fast-path byte filter avoids allocating args/env string slices for
		// the ~99% of user processes that do not carry this owner mark.
		if !bytes.Contains(buf, needle) {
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

// Unmarked returns the process pid when it runs as the current user and the
// system hides its environment, so no owner mark can be read on it: macOS 27
// hides the environment of its own programs, such as /bin/sleep and
// /bin/zsh, from other processes, while it still shows their arguments.
// OwnedProcesses cannot find such a process, though it may carry the mark.
// The ref's start time tells it from a later process with the same PID.
func Unmarked(pid int) (UnmarkedProcess, bool) {
	if pid <= 0 {
		return UnmarkedProcess{}, false
	}
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || int(info.Proc.P_pid) != pid || int(info.Eproc.Pcred.P_ruid) != os.Getuid() {
		return UnmarkedProcess{}, false
	}
	buf, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return UnmarkedProcess{}, false
	}
	args, env := procargs(buf)
	if len(args) == 0 || len(env) > 0 {
		return UnmarkedProcess{}, false
	}
	start := info.Proc.P_starttime
	return UnmarkedProcess{Ref: ProcessRef{PID: pid, Start: start.Sec*1_000_000 + int64(start.Usec)}, Args: args}, true
}
