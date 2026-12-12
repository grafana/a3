package proc

import (
	"os"

	"golang.org/x/sys/unix"
)

// processTable reads the current user's processes with one sysctl.
func processTable() ([]processEntry, error) {
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.uid", os.Getuid())
	if err != nil {
		return nil, err
	}
	table := make([]processEntry, 0, len(procs))
	for _, info := range procs {
		start := info.Proc.P_starttime
		table = append(table, processEntry{
			ref:  ProcessRef{PID: int(info.Proc.P_pid), Start: start.Sec*1_000_000 + int64(start.Usec)},
			ppid: int(info.Eproc.Ppid),
		})
	}
	return table, nil
}
