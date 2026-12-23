package proc

import (
	"os"
	"strconv"
	"strings"
)

func ownedProcesses(owner string) ([]OwnedProcess, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var owned []OwnedProcess
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		data, err := os.ReadFile("/proc/" + entry.Name() + "/environ")
		if err != nil {
			continue
		}
		value, ok := ownerValue(strings.Split(string(data), "\x00"), owner)
		if !ok {
			continue
		}
		process := OwnedProcess{PID: pid, Owner: value}
		if cmdline, err := os.ReadFile("/proc/" + entry.Name() + "/cmdline"); err == nil {
			process.Args = strings.Split(strings.TrimRight(string(cmdline), "\x00"), "\x00")
		}
		owned = append(owned, process)
	}
	return owned, nil
}

// Unmarked finds no process here: the system shows the environment of the
// current user's processes, so OwnedProcesses reads their marks.
func Unmarked(int) (UnmarkedProcess, bool) {
	return UnmarkedProcess{}, false
}
