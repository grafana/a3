package a3

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

type process interface {
	PID() int
	PGID() int
	Stdin() io.WriteCloser
	Stdout() io.Reader
	Stderr() io.Reader
	Wait() error
	Signal(sig os.Signal) error
	Kill() error
}

type processRunner interface {
	StartProcess(context.Context, CommandSpec) (process, error)
}

type osProcessRunner struct{}

func (osProcessRunner) StartProcess(ctx context.Context, spec CommandSpec) (process, error) {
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
	return &osProcess{cmd: cmd, stdin: stdin, stdout: stdout, stderr: stderr, pgid: pgid}, nil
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
	if p.pgid > 0 {
		if err := syscall.Kill(-p.pgid, sig.(syscall.Signal)); err == nil || errors.Is(err, syscall.ESRCH) {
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

func exitCodeFromError(err error) int {
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}

func scanLines(r io.Reader, typ EventType, emit func(Event)) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		emit(Event{Type: typ, Time: time.Now(), Data: sc.Text()})
	}
}

func normalizeInput(text string) string {
	if text == "" || strings.HasSuffix(text, "\n") {
		return text
	}
	return text + "\n"
}

func waitContext(ctx context.Context, done <-chan struct{}) error {
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func signalName(sig os.Signal) string {
	if sig == nil {
		return ""
	}
	return fmt.Sprint(sig)
}

var _ = signalName
