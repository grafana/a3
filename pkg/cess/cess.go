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

type OSRunner struct{}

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
