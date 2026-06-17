package cess

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
)

type Command struct {
	Path    string
	Args    []string
	Env     []string
	Workdir string
}

type Runner interface {
	Start(context.Context, Command) (Process, error)
}

type RunnerFunc func(context.Context, Command) (Process, error)

func (f RunnerFunc) Start(ctx context.Context, spec Command) (Process, error) {
	return f(ctx, spec)
}

type Process interface {
	PID() int
	PGID() int
	Stdin() io.WriteCloser
	Stdout() io.Reader
	Stderr() io.Reader
	Wait() error
	Signal(os.Signal) error
	Kill() error
}

func Start(ctx context.Context, spec Command) (Process, error) {
	return start(ctx, spec)
}

func ExitCode(err error) int {
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}
