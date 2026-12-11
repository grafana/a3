//go:build windows

package proc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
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
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_SUSPENDED}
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

	job, err := attachJobObject(cmd.Process.Pid)
	if err != nil {
		closeStdoutPipe()
		closeStderrPipe()
		return nil, abortWindowsStart(cmd, err)
	}
	owned := &windowsJob{handle: job, pid: cmd.Process.Pid}
	for _, entry := range cmd.Environ() {
		key, value, ok := strings.Cut(entry, "=")
		if ok && strings.EqualFold(key, OwnerEnv) {
			owned.owner = value
		}
	}
	windowsJobs.Lock()
	windowsJobs.all[owned] = struct{}{}
	windowsJobs.Unlock()
	if err := resumeWindowsProcess(cmd.Process.Pid); err != nil {
		owned.mu.Lock()
		cleanupErr := owned.killLocked()
		owned.mu.Unlock()
		closeStdoutPipe()
		closeStderrPipe()
		return nil, abortWindowsStart(cmd, errors.Join(err, cleanupErr))
	}
	proc := &osProcess{cmd: cmd, stdin: stdin, stdout: stdout, stderr: stderr, job: owned, done: make(chan struct{})}
	go proc.watchContext(ctx)
	return proc, nil
}

// abortWindowsStart reaps a root that never ran. Its intentional killed exit is
// not an additional startup failure; unexpected cleanup failures are returned.
func abortWindowsStart(cmd *exec.Cmd, cause error) error {
	killErr := cmd.Process.Kill()
	if errors.Is(killErr, os.ErrProcessDone) {
		killErr = nil
	}
	waitErr := cmd.Wait()
	var exitErr *exec.ExitError
	if errors.As(waitErr, &exitErr) {
		waitErr = nil
	}
	return errors.Join(cause, killErr, waitErr)
}

// resumeWindowsProcess resumes the initial thread only after job assignment.
func resumeWindowsProcess(pid int) (err error) {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return fmt.Errorf("snapshot suspended process threads: %w", err)
	}
	defer func() { err = errors.Join(err, windows.CloseHandle(snapshot)) }()
	entry := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
	for err = windows.Thread32First(snapshot, &entry); err == nil; err = windows.Thread32Next(snapshot, &entry) {
		if entry.OwnerProcessID != uint32(pid) {
			continue
		}
		thread, openErr := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
		if openErr != nil {
			return openErr
		}
		_, resumeErr := windows.ResumeThread(thread)
		return errors.Join(resumeErr, windows.CloseHandle(thread))
	}
	return fmt.Errorf("find suspended process thread: %w", err)
}

// attachJobObject establishes ownership before the suspended root can spawn.
// Breakaway is not permitted. Closing the last retained handle also kills the
// tree, but normal Wait keeps a nonempty job available for Client.Close.
func attachJobObject(pid int) (windows.Handle, error) {
	if pid <= 0 {
		return 0, errors.New("proc: invalid job root PID")
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, fmt.Errorf("create process job: %w", err)
	}
	fail := func(cause error) (windows.Handle, error) { return 0, errors.Join(cause, windows.CloseHandle(job)) }
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE}}
	_, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
	if err != nil {
		return fail(fmt.Errorf("configure process job: %w", err))
	}
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return fail(fmt.Errorf("open job root: %w", err))
	}
	err = errors.Join(windows.AssignProcessToJobObject(job, process), windows.CloseHandle(process))
	if err != nil {
		return fail(fmt.Errorf("assign process job: %w", err))
	}
	return job, nil
}

type osProcess struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.Reader
	stderr io.Reader

	job     *windowsJob
	killErr error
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
	p.job.mu.Lock()
	p.stopped = true
	p.job.mu.Unlock()
}

func (p *osProcess) Wait() error {
	err := p.cmd.Wait()
	p.job.mu.Lock()
	p.job.exited = true
	var cleanupErr error
	if p.stopped {
		cleanupErr = p.job.killLocked()
	} else {
		// Empty jobs need no retained handle. Nonempty jobs survive normal exit
		// so later owner cleanup can still terminate detached descendants.
		pids, queryErr := p.job.pidsLocked()
		cleanupErr = queryErr
		if queryErr == nil && len(pids) == 0 {
			cleanupErr = p.job.closeLocked()
		}
	}
	err = errors.Join(err, cleanupErr, p.killErr)
	p.job.mu.Unlock()
	p.once.Do(func() { close(p.done) })
	return err
}

func (p *osProcess) watchContext(ctx context.Context) {
	select {
	case <-ctx.Done():
		// Kill records failures for Wait as well as returning them to direct callers.
		if err := p.Kill(); err != nil {
			return
		}
	case <-p.done:
	}
}

func (p *osProcess) Signal(_ os.Signal) error { return p.Kill() }

func (p *osProcess) Kill() error {
	p.job.mu.Lock()
	defer p.job.mu.Unlock()
	p.stopped = true
	err := p.job.killLocked()
	if err != nil {
		// Ending the root is still useful, but cannot hide a failed tree cleanup.
		rootErr := p.cmd.Process.Kill()
		if errors.Is(rootErr, os.ErrProcessDone) {
			rootErr = nil
		}
		err = errors.Join(err, rootErr)
		p.killErr = errors.Join(p.killErr, err)
	}
	return err
}
