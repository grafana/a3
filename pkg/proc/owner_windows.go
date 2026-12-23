//go:build windows

package proc

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Jobs retain kernel ownership even after the launcher exits or a descendant
// removes OwnerEnv. Only jobs created here enter this registry.
var windowsJobs = struct {
	sync.Mutex
	all map[*windowsJob]struct{}
}{all: make(map[*windowsJob]struct{})}

type windowsJob struct {
	mu     sync.Mutex
	handle windows.Handle
	owner  string
	pid    int
	exited bool
}

func jobSnapshot() []*windowsJob {
	windowsJobs.Lock()
	defer windowsJobs.Unlock()
	jobs := make([]*windowsJob, 0, len(windowsJobs.all))
	for job := range windowsJobs.all {
		jobs = append(jobs, job)
	}
	return jobs
}

func (j *windowsJob) closeLocked() error {
	if j.handle == 0 {
		return nil
	}
	if err := windows.CloseHandle(j.handle); err != nil {
		return fmt.Errorf("close process job: %w", err)
	}
	j.handle = 0
	windowsJobs.Lock()
	delete(windowsJobs.all, j)
	windowsJobs.Unlock()
	return nil
}

func (j *windowsJob) killLocked() error {
	if j.handle == 0 {
		return nil
	}
	if err := windows.TerminateJobObject(j.handle, 1); err != nil {
		return fmt.Errorf("terminate process job: %w", err)
	}
	return j.closeLocked()
}

func (j *windowsJob) pidsLocked() ([]uintptr, error) {
	if j.handle == 0 {
		return nil, nil
	}
	// The native header is two DWORDs, followed by pointer-sized process IDs.
	headerWords := 8 / int(unsafe.Sizeof(uintptr(0)))
	for count := 64; ; {
		buf := make([]uintptr, headerWords+count)
		header := (*struct{ Assigned, Count uint32 })(unsafe.Pointer(&buf[0]))
		err := windows.QueryInformationJobObject(j.handle, windows.JobObjectBasicProcessIdList, uintptr(unsafe.Pointer(&buf[0])), uint32(len(buf)*int(unsafe.Sizeof(uintptr(0)))), nil)
		if errors.Is(err, windows.ERROR_MORE_DATA) {
			count = max(count*2, int(header.Assigned))
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("list process job: %w", err)
		}
		if int(header.Count) > count {
			return nil, errors.New("proc: invalid job process count")
		}
		return buf[headerWords : headerWords+int(header.Count)], nil
	}
}

// KillOwned terminates only jobs started here whose owner matches this path.
// Completed launchers' jobs remain available until their descendants are ended.
func KillOwned(owner string) error {
	if owner == "" {
		return errors.New("proc: empty process owner")
	}
	var result error
	for _, job := range jobSnapshot() {
		if job.owner != owner && !strings.HasPrefix(job.owner, owner+"/") {
			continue
		}
		job.mu.Lock()
		result = errors.Join(result, job.killLocked())
		job.mu.Unlock()
	}
	return result
}

// OwnedProcesses lists live members of jobs started here with this owner path.
// Windows job membership supplies ownership even when descendants erase their
// environment mark. Command arguments are unavailable from the job inventory.
func OwnedProcesses(owner string) ([]OwnedProcess, error) {
	if owner == "" {
		return nil, errors.New("proc: empty process owner")
	}
	var owned []OwnedProcess
	var result error
	for _, job := range jobSnapshot() {
		if job.owner != owner && !strings.HasPrefix(job.owner, owner+"/") {
			continue
		}
		job.mu.Lock()
		pids, err := job.pidsLocked()
		if err == nil && len(pids) == 0 && job.exited {
			err = job.closeLocked()
		}
		for _, pid := range pids {
			owned = append(owned, OwnedProcess{PID: int(pid), Owner: job.owner})
		}
		job.mu.Unlock()
		result = errors.Join(result, err)
	}
	return owned, result
}

var isProcessInJob = windows.NewLazySystemDLL("kernel32.dll").NewProc("IsProcessInJob")

// Descendants returns stable identities from the job of a launcher started
// here. An unmanaged root cannot be inspected through this ownership registry.
func Descendants(pid int) ([]ProcessRef, error) {
	for _, job := range jobSnapshot() {
		if job.pid != pid {
			continue
		}
		job.mu.Lock()
		pids, err := job.pidsLocked()
		var refs []ProcessRef
		for _, child := range pids {
			if int(child) == pid {
				continue
			}
			ref, found, refErr := job.processRefLocked(uint32(child))
			err = errors.Join(err, refErr)
			if found {
				refs = append(refs, ref)
			}
		}
		job.mu.Unlock()
		return refs, err
	}
	return nil, fmt.Errorf("proc: unmanaged descendant inspection: %w", errors.ErrUnsupported)
}

func (j *windowsJob) processRefLocked(pid uint32) (ref ProcessRef, found bool, err error) {
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return ProcessRef{}, false, nil
	} // Exited during enumeration.
	if err != nil {
		return ProcessRef{}, false, err
	}
	defer func() { err = errors.Join(err, windows.CloseHandle(handle)) }()
	// An enumerated PID may have exited and been reused before OpenProcess.
	var member int32
	ok, _, callErr := isProcessInJob.Call(uintptr(handle), uintptr(j.handle), uintptr(unsafe.Pointer(&member)))
	if ok == 0 {
		return ProcessRef{}, false, callErr
	}
	if member == 0 {
		return ProcessRef{}, false, nil
	}
	start, err := processStart(handle)
	if err != nil {
		return ProcessRef{}, false, err
	}
	return ProcessRef{PID: int(pid), Start: start}, true, nil
}

func processStart(handle windows.Handle) (int64, error) {
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(handle, &created, &exited, &kernel, &user); err != nil {
		return 0, err
	}
	return created.Nanoseconds(), nil
}

// KillRefs terminates each exact process identity through its open handle;
// a process that reused the PID is left alone. Invalid identities are errors.
func KillRefs(refs []ProcessRef) error {
	var result error
	for _, ref := range refs {
		result = errors.Join(result, killRef(ref))
	}
	return result
}

func killRef(ref ProcessRef) (err error) {
	if ref.PID <= 0 || ref.Start <= 0 {
		return errors.New("proc: invalid process identity")
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, uint32(ref.PID))
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return nil
	} // Already gone.
	if err != nil {
		return fmt.Errorf("open process %d for identity cleanup: %w", ref.PID, err)
	}
	defer func() { err = errors.Join(err, windows.CloseHandle(handle)) }()
	start, err := processStart(handle)
	if err != nil {
		return err
	}
	if start != ref.Start {
		return nil
	}
	state, err := windows.WaitForSingleObject(handle, 0)
	if err != nil {
		return err
	}
	if state == windows.WAIT_OBJECT_0 {
		return nil
	}
	err = windows.TerminateProcess(handle, 1)
	if err != nil {
		// A concurrent Job termination can finish between the exit check and
		// TerminateProcess, which reports access denied for an exited process.
		// Only a signaled process handle establishes that cleanup succeeded.
		state, waitErr := windows.WaitForSingleObject(handle, 1000)
		if waitErr == nil && state == windows.WAIT_OBJECT_0 {
			return nil
		}
		return fmt.Errorf("terminate process %d: %w", ref.PID, errors.Join(err, waitErr))
	}
	return nil
}

// Unmarked is a macOS-specific fallback; Windows tracks membership with jobs.
func Unmarked(int) (UnmarkedProcess, bool) { return UnmarkedProcess{}, false }
