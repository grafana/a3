//go:build unix

package cess

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"syscall"
)

func (OSRunner) Start(ctx context.Context, spec Command) (Process, error) {
	cmd := exec.CommandContext(ctx, spec.Path, spec.Args...)
	cmd.Dir = spec.Workdir
	if len(spec.Env) > 0 {
		cmd.Env = append(os.Environ(), spec.Env...)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}

	pgid, err := syscall.Getpgid(cmd.Process.Pid)
	if err != nil {
		pgid = cmd.Process.Pid
	}
	return &osProcess{
		cmd:    cmd,
		stdin:  stdin,
		stdout: stdout,
		stderr: stderr,
		pgid:   pgid,
	}, nil
}

type osProcess struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.Reader
	stderr io.Reader
	pgid   int
}

func (p *osProcess) PID() int              { return p.cmd.Process.Pid }
func (p *osProcess) PGID() int             { return p.pgid }
func (p *osProcess) Stdin() io.WriteCloser { return p.stdin }
func (p *osProcess) Stdout() io.Reader     { return p.stdout }
func (p *osProcess) Stderr() io.Reader     { return p.stderr }
func (p *osProcess) Wait() error           { return p.cmd.Wait() }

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
