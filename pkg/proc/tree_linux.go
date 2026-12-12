package proc

import (
	"os"
	"strconv"
	"strings"
)

// processTable reads every process in /proc: the parent and the start time
// are fields 4 and 22 of /proc/<pid>/stat, counted after the command name.
func processTable() ([]processEntry, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var table []processEntry
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		data, err := os.ReadFile("/proc/" + entry.Name() + "/stat")
		if err != nil {
			continue
		}
		// The command name is in parentheses and may hold spaces.
		end := strings.LastIndexByte(string(data), ')')
		if end < 0 {
			continue
		}
		fields := strings.Fields(string(data)[end+1:])
		if len(fields) < 20 {
			continue
		}
		ppid, err1 := strconv.Atoi(fields[1])
		start, err2 := strconv.ParseInt(fields[19], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		table = append(table, processEntry{ref: ProcessRef{PID: pid, Start: start}, ppid: ppid})
	}
	return table, nil
}
