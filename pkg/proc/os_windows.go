//go:build windows

package proc

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

func start(ctx context.Context, spec Command) (Process, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}

	cmd := exec.Command(spec.Path, spec.Args...)
	cmd.Dir = spec.Workdir
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if len(spec.Env) > 0 {
		cmd.Env = append(os.Environ(), spec.Env...)
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, closeStdout, closeStdoutPipe, err := outputPipe(func(w *os.File) {
		cmd.Stdout = w
	})
	if err != nil {
		return nil, err
	}
	stderr, closeStderr, closeStderrPipe, err := outputPipe(func(w *os.File) {
		cmd.Stderr = w
	})
	if err != nil {
		closeStdoutPipe()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		closeStdoutPipe()
		closeStderrPipe()
		return nil, err
	}
	closeStdout()
	closeStderr()

	job := attachJobObject(cmd.Process.Pid)
	proc := &osProcess{
		cmd:    cmd,
		stdin:  stdin,
		stdout: stdout,
		stderr: stderr,
		job:    job,
		done:   make(chan struct{}),
	}
	go proc.watchContext(ctx)
	return proc, nil
}

// attachJobObject creates a Windows Job Object and assigns pid to it so Kill
// and Signal can terminate the entire process tree via TerminateJobObject. It
// intentionally does not set JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE so background
// servers started by a turn survive when Wait closes the handle after a normal
// exit. If assignment fails (for example, the process already exited or an
// enclosing job forbids nesting), it closes the job handle and returns 0 so
// callers fall back to direct process termination.
func attachJobObject(pid int) windows.Handle {
	if pid <= 0 {
		return 0
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
			LimitFlags: windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK,
		},
	}
	_, err = windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	)
	if err != nil {
		_ = windows.CloseHandle(job)
		return 0
	}
	procHandle, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		_ = windows.CloseHandle(job)
		return 0
	}
	assignErr := windows.AssignProcessToJobObject(job, procHandle)
	_ = windows.CloseHandle(procHandle)
	if assignErr != nil {
		_ = windows.CloseHandle(job)
		return 0
	}
	return job
}

type osProcess struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.Reader
	stderr io.Reader

	jobMu   sync.Mutex
	job     windows.Handle
	stopped bool

	done chan struct{}
	once sync.Once
}

func (p *osProcess) PID() int              { return p.cmd.Process.Pid }
func (p *osProcess) PGID() int             { return p.cmd.Process.Pid }
func (p *osProcess) Stdin() io.WriteCloser { return p.stdin }
func (p *osProcess) Stdout() io.Reader     { return p.stdout }
func (p *osProcess) Stderr() io.Reader     { return p.stderr }

// MarkStopped instructs Wait to terminate any surviving descendants in the
// Windows Job Object once the root process exits, so a graceful protocol stop
// cannot leave orphaned child processes behind.
func (p *osProcess) MarkStopped() {
	p.jobMu.Lock()
	p.stopped = true
	p.jobMu.Unlock()
}

func (p *osProcess) Wait() error {
	err := p.cmd.Wait()
	// Release the job handle without terminating surviving background servers
	// on a normal exit; terminate the job tree if this process was stopped.
	p.jobMu.Lock()
	job := p.job
	p.job = 0
	stopped := p.stopped
	if job != 0 {
		if stopped {
			_ = windows.TerminateJobObject(job, 1)
		}
		_ = windows.CloseHandle(job)
	}
	p.jobMu.Unlock()
	p.once.Do(func() { close(p.done) })
	return err
}

func (p *osProcess) watchContext(ctx context.Context) {
	select {
	case <-ctx.Done():
		_ = p.Kill()
	case <-p.done:
	}
}

func (p *osProcess) Signal(_ os.Signal) error {
	// Windows does not deliver POSIX signals like SIGTERM; terminate the job tree instead.
	return p.Kill()
}

func (p *osProcess) Kill() error {
	p.jobMu.Lock()
	p.stopped = true
	job := p.job
	var termErr error
	if job != 0 {
		termErr = windows.TerminateJobObject(job, 1)
	}
	p.jobMu.Unlock()
	if job != 0 && termErr == nil {
		return nil
	}
	if err := p.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}
	return nil
}
