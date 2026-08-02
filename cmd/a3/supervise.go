package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/grafana/a3/pkg/a3"
)

const (
	superviseProtocolVersion = "a3-supervise/1"
	superviseMaxLineBytes    = 16 * 1024 * 1024
	superviseStopTimeout     = 5 * time.Second
)

func runSupervise(ctx context.Context, args []string, stdout, stderr io.Writer, stdin io.Reader, cfg runConfig) int {
	fs := flag.NewFlagSet("supervise", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: a3 supervise [--workdir dir] -- <command> [args...]")
		fs.PrintDefaults()
	}
	var workdir string
	var printProtocolVersion bool
	fs.StringVar(&workdir, "workdir", "", "child process working directory")
	fs.BoolVar(&printProtocolVersion, "protocol-version", false, "print the supervisor protocol version")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if printProtocolVersion {
		fmt.Fprintln(stdout, superviseProtocolVersion)
		return 0
	}
	command := fs.Args()
	if len(command) == 0 {
		fmt.Fprintln(stderr, "supervise requires a command after --")
		return 2
	}

	handler := &superviseHandler{stdout: stdout, stderr: stderr}
	client, cleanup := a3.NewClient(
		a3.WithStateDir(cfg.stateDir),
		a3.WithMaxConcurrent(1),
		a3.WithOutputRetention(false),
		a3.WithHandler(handler),
	)
	defer func() {
		if err := cleanup(); err != nil {
			fmt.Fprintf(stderr, "stop supervised command: %v\n", err)
		}
	}()

	ctx, stopSignals := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	process, err := client.StartCommand(ctx, a3.Request{}, a3.CommandSpec{
		Path:    command[0],
		Args:    command[1:],
		Workdir: workdir,
	})
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}

	inputDone := make(chan error, 1)
	go func() {
		inputDone <- forwardSupervisedInput(process.Input(), stdin)
	}()
	waitDone := make(chan superviseResult, 1)
	go func() {
		result, waitErr := process.Wait(context.Background())
		waitDone <- superviseResult{result: result, err: waitErr}
	}()

	for {
		select {
		case result := <-waitDone:
			if err := handler.Err(); err != nil {
				fmt.Fprintln(stderr, err)
				return 1
			}
			if result.err != nil && result.result.ExitCode <= 0 {
				fmt.Fprintln(stderr, result.err)
				return 1
			}
			return result.result.ExitCode
		case err := <-inputDone:
			inputDone = nil
			if err == nil {
				continue
			}
			fmt.Fprintf(stderr, "forward supervised input: %v\n", err)
			if stopErr := killSupervisedProcess(process); stopErr != nil {
				fmt.Fprintf(stderr, "stop supervised command: %v\n", stopErr)
			}
			return 1
		case <-ctx.Done():
			if err := killSupervisedProcess(process); err != nil {
				fmt.Fprintf(stderr, "stop supervised command: %v\n", err)
			}
			return 1
		}
	}
}

func forwardSupervisedInput(input io.WriteCloser, stdin io.Reader) error {
	scanner := bufio.NewScanner(stdin)
	// Match the process capture contract while retaining the trailing newline
	// that Process.Input requires for an empty protocol record.
	scanner.Buffer(make([]byte, 0, 64*1024), superviseMaxLineBytes+1)
	for scanner.Scan() {
		if _, err := fmt.Fprintf(input, "%s\n", scanner.Bytes()); err != nil {
			return errors.Join(err, input.Close())
		}
	}
	return errors.Join(scanner.Err(), input.Close())
}

type superviseResult struct {
	result a3.Result
	err    error
}

func killSupervisedProcess(process *a3.Process) error {
	ctx, cancel := context.WithTimeout(context.Background(), superviseStopTimeout)
	defer cancel()
	return process.Kill(ctx)
}

type superviseHandler struct {
	stdout io.Writer
	stderr io.Writer

	mu  sync.Mutex
	err error
}

func (*superviseHandler) Started(ctx context.Context, _ a3.ProcessInfo) context.Context {
	return ctx
}

func (h *superviseHandler) Event(_ context.Context, event a3.Event) {
	var writer io.Writer
	switch event.Type {
	case a3.EventStdout:
		writer = h.stdout
	case a3.EventStderr:
		writer = h.stderr
	default:
		return
	}
	if _, err := fmt.Fprintln(writer, event.Data); err != nil {
		h.mu.Lock()
		h.err = errors.Join(h.err, err)
		h.mu.Unlock()
	}
}

func (*superviseHandler) Finished(context.Context, a3.Result) {}

func (h *superviseHandler) Err() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.err
}
