// Package proc starts subprocesses with captured standard streams.
package proc

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
)

// Command describes a subprocess to start.
type Command struct {
	// Path is the executable path.
	Path string
	// Args are command arguments excluding argv[0].
	Args []string
	// Env contains KEY=value additions to the child environment.
	Env []string
	// Workdir is the child process working directory.
	Workdir string
}

// Runner starts commands and returns live processes.
type Runner interface {
	// Start launches spec and returns the live process.
	Start(context.Context, Command) (Process, error)
}

// RunnerFunc adapts a function to Runner.
type RunnerFunc func(context.Context, Command) (Process, error)

// Start calls f(ctx, spec).
func (f RunnerFunc) Start(ctx context.Context, spec Command) (Process, error) {
	return f(ctx, spec)
}

// Process is a started subprocess with captured streams.
type Process interface {
	// PID returns the process ID.
	PID() int
	// PGID returns the process group ID.
	PGID() int
	// Stdin returns the process standard input writer.
	Stdin() io.WriteCloser
	// Stdout returns the process standard output reader.
	Stdout() io.Reader
	// Stderr returns the process standard error reader.
	Stderr() io.Reader
	// Wait waits for the process to exit.
	Wait() error
	// Signal sends sig to the process or process group.
	Signal(os.Signal) error
	// Kill forcefully terminates the process or process group. On Windows it
	// also ends retained Job descendants after a normal Wait.
	Kill() error
}

// Start launches spec with the default OS process runner.
func Start(ctx context.Context, spec Command) (Process, error) {
	return start(ctx, spec)
}

// ExitCode returns the process exit code represented by err.
//
// Nil errors map to 0. Non-exit errors map to -1.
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
