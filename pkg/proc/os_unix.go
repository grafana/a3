//go:build unix

package proc

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
)

func start(ctx context.Context, spec Command) (Process, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}

	cmd := exec.Command(spec.Path, spec.Args...)
	cmd.Dir = spec.Workdir
	if len(spec.Env) > 0 {
		cmd.Env = append(os.Environ(), spec.Env...)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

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

	pgid, err := syscall.Getpgid(cmd.Process.Pid)
	if err != nil {
		pgid = cmd.Process.Pid
	}
	proc := &osProcess{
		cmd:    cmd,
		stdin:  stdin,
		stdout: stdout,
		stderr: stderr,
		pgid:   pgid,
		done:   make(chan struct{}),
	}
	go proc.watchContext(ctx)
	return proc, nil
}

type osProcess struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.Reader
	stderr io.Reader
	pgid   int
	done   chan struct{}
	once   sync.Once
}

func (p *osProcess) PID() int              { return p.cmd.Process.Pid }
func (p *osProcess) PGID() int             { return p.pgid }
func (p *osProcess) Stdin() io.WriteCloser { return p.stdin }
func (p *osProcess) Stdout() io.Reader     { return p.stdout }
func (p *osProcess) Stderr() io.Reader     { return p.stderr }
func (p *osProcess) Wait() error {
	err := p.cmd.Wait()
	p.reapGroup()
	p.once.Do(func() { close(p.done) })
	return err
}

// reapGroup kills any processes left in the child's process group once the
// direct child has exited. Survivors are orphaned grandchildren, such as a dev
// server the agent started and never stopped. They inherit the stdout and
// stderr write ends, so leaving them alive keeps those pipes open, the output
// readers never reach EOF, and the run hangs until an external timeout. Killing
// the group closes the descriptors so the readers can finish.
func (p *osProcess) reapGroup() {
	if p.pgid <= 0 {
		return
	}
	_ = syscall.Kill(-p.pgid, syscall.SIGKILL)
}

func (p *osProcess) watchContext(ctx context.Context) {
	select {
	case <-ctx.Done():
		_ = p.Kill()
	case <-p.done:
	}
}

func (p *osProcess) Signal(sig os.Signal) error {
	sysSig, ok := sig.(syscall.Signal)
	if p.pgid > 0 && ok {
		if err := syscall.Kill(-p.pgid, sysSig); err == nil || errors.Is(err, syscall.ESRCH) {
			return nil
		}
	}
	return p.cmd.Process.Signal(sig)
}

func (p *osProcess) Kill() error {
	if p.pgid > 0 {
		if err := syscall.Kill(-p.pgid, syscall.SIGKILL); err == nil || errors.Is(err, syscall.ESRCH) {
			return nil
		}
	}
	return p.cmd.Process.Kill()
}
