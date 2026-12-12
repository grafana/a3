//go:build !unix && !windows

package proc

import (
	"context"
	"io"
	"os"
	"os/exec"
)

func start(ctx context.Context, spec Command) (Process, error) {
	cmd := exec.CommandContext(ctx, spec.Path, spec.Args...)
	cmd.Dir = spec.Workdir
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

	return &osProcess{
		cmd:    cmd,
		stdin:  stdin,
		stdout: stdout,
		stderr: stderr,
	}, nil
}

type osProcess struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.Reader
	stderr io.Reader
}

func (p *osProcess) PID() int              { return p.cmd.Process.Pid }
func (p *osProcess) PGID() int             { return p.cmd.Process.Pid }
func (p *osProcess) Stdin() io.WriteCloser { return p.stdin }
func (p *osProcess) Stdout() io.Reader     { return p.stdout }
func (p *osProcess) Stderr() io.Reader     { return p.stderr }
func (p *osProcess) Wait() error           { return p.cmd.Wait() }
func (p *osProcess) Signal(sig os.Signal) error {
	return p.cmd.Process.Signal(sig)
}
func (p *osProcess) Kill() error {
	return p.cmd.Process.Kill()
}
