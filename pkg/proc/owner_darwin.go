package proc

import (
	"os"

	"golang.org/x/sys/unix"
)

func ownedProcesses(owner string) ([]OwnedProcess, error) {
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.uid", os.Getuid())
	if err != nil {
		return nil, err
	}
	pids := make([]int, 0, len(procs))
	for _, info := range procs {
		pid := int(info.Proc.P_pid)
		if pid > 0 && pid != os.Getpid() {
			pids = append(pids, pid)
		}
	}
	return scanDarwinOwnedProcesses(owner, pids, func(pid int) ([]byte, error) {
		return unix.SysctlRaw("kern.procargs2", pid)
	})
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
