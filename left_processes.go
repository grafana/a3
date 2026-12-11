package a3

import (
	"errors"
	"strings"

	"github.com/grafana/a3/pkg/proc"
)

// maxLeftCommandBytes bounds the command line of a LeftProcess.
const maxLeftCommandBytes = 300

// LeftProcess is a process that one of the client's conversations started
// and that still runs, such as a dev server a CLI left running after its
// turn. A running conversation's CLI and its commands are listed too; the
// caller knows which conversations ended.
type LeftProcess struct {
	PID int
	// ConversationID is the conversation that started it.
	ConversationID string
	// Command is its command line, cut to a few hundred bytes.
	Command string
}

// LeftProcesses lists the processes that the client's conversations started
// and that still run, with one scan of the process table. Concurrent callers
// share an in-flight scan so periodic observers and simultaneous turn finishes
// do not duplicate whole-user process scans. A stopped conversation ends its
// own; Close ends them all. Windows lists retained a3 job members, without
// command arguments. Unsupported platforms return errors.ErrUnsupported.
func (c *Client) LeftProcesses() ([]LeftProcess, error) {
	c.leftScanMu.Lock()
	if active := c.leftScanWait; active != nil {
		c.leftScanMu.Unlock()
		<-active.wait
		return append([]LeftProcess(nil), active.done...), active.err
	}
	scan := &leftProcessScan{wait: make(chan struct{})}
	c.leftScanWait = scan
	c.leftScanMu.Unlock()

	processes, err := proc.OwnedProcesses(c.owner)
	left := make([]LeftProcess, 0, len(processes))
	for _, process := range processes {
		rest, ok := strings.CutPrefix(process.Owner, c.owner+"/")
		if !ok {
			continue
		}
		id, _, _ := strings.Cut(rest, "/")
		left = append(left, LeftProcess{PID: process.PID, ConversationID: id, Command: commandLine(process.Args)})
	}

	scan.done = left
	scan.err = err
	c.leftScanMu.Lock()
	c.leftScanWait = nil
	c.leftScanMu.Unlock()
	close(scan.wait)
	return append([]LeftProcess(nil), left...), err
}

// StopLeftProcesses ends the processes that the conversation id started and
// that still run.
func (c *Client) StopLeftProcesses(id string) error {
	// An id with a slash would select other conversations, since the marks
	// form a path.
	if id == "" || strings.Contains(id, "/") {
		return errors.New("a3: invalid conversation id")
	}
	return proc.KillOwned(c.owner + "/" + id)
}

func commandLine(args []string) string {
	command := strings.Join(args, " ")
	if len(command) <= maxLeftCommandBytes {
		return command
	}
	cut := maxLeftCommandBytes
	for cut > 0 && command[cut]&0xC0 == 0x80 {
		cut--
	}
	return command[:cut] + "…"
}
