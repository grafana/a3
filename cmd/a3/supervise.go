package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sync"
	"time"

	"github.com/grafana/a3/pkg/a3"
)

const (
	superviseProtocolVersion = "a3-supervise/1"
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

	signalCh := make(chan os.Signal, 2)
	signal.Notify(signalCh, superviseSignals()...)
	defer signal.Stop(signalCh)
	startCtx := context.Background()
	if ctx != nil {
		startCtx = context.WithoutCancel(ctx)
	}
	process, err := client.StartCommand(startCtx, a3.Request{}, a3.CommandSpec{
		Path:     command[0],
		Args:     command[1:],
		Workdir:  workdir,
		RawStdio: true,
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

	var inputErr error
	for {
		// A completed child is authoritative. Check it before entering a select
		// where a concurrent stdin pipe closure could otherwise win at random.
		select {
		case result := <-waitDone:
			return finishSupervisedProcess(result, inputErr, handler, stderr)
		default:
		}
		select {
		case result := <-waitDone:
			return finishSupervisedProcess(result, inputErr, handler, stderr)
		case err := <-inputDone:
			inputDone = nil
			if err == nil {
				continue
			}
			inputErr = err
			result, stopErr := awaitSupervisedExitAfterInput(ctx, process, waitDone, signalCh)
			if stopErr != nil {
				fmt.Fprintf(stderr, "stop supervised command: %v\n", stopErr)
			}
			return finishSupervisedStop(result, inputErr, stopErr, handler, stderr)
		case sig := <-signalCh:
			result, stopErr := awaitSupervisedExit(process, waitDone, signalCh, sig)
			if stopErr != nil {
				fmt.Fprintf(stderr, "stop supervised command: %v\n", stopErr)
			}
			return finishSupervisedStop(result, inputErr, stopErr, handler, stderr)
		case <-contextDone(ctx):
			result, stopErr := awaitSupervisedExit(process, waitDone, signalCh, superviseTerminationSignal())
			if stopErr != nil {
				fmt.Fprintf(stderr, "stop supervised command: %v\n", stopErr)
			}
			return finishSupervisedStop(result, inputErr, stopErr, handler, stderr)
		}
	}
}

func forwardSupervisedInput(input io.WriteCloser, stdin io.Reader) error {
	_, copyErr := io.Copy(input, stdin)
	return errors.Join(copyErr, input.Close())
}

type superviseResult struct {
	result a3.Result
	err    error
}

func contextDone(ctx context.Context) <-chan struct{} {
	if ctx == nil {
		return nil
	}
	return ctx.Done()
}

func awaitSupervisedExit(process *a3.Process, waitDone <-chan superviseResult, signalCh <-chan os.Signal, sig os.Signal) (superviseResult, error) {
	if err := process.Signal(sig); err != nil {
		return forceSupervisedExit(process, waitDone, err)
	}
	timer := time.NewTimer(superviseStopTimeout)
	defer timer.Stop()
	select {
	case result := <-waitDone:
		return result, nil
	case <-signalCh:
		return forceSupervisedExit(process, waitDone, nil)
	case <-timer.C:
		return forceSupervisedExit(process, waitDone, nil)
	}
}

func awaitSupervisedExitAfterInput(ctx context.Context, process *a3.Process, waitDone <-chan superviseResult, signalCh <-chan os.Signal) (superviseResult, error) {
	timer := time.NewTimer(superviseStopTimeout)
	defer timer.Stop()
	select {
	case result := <-waitDone:
		return result, nil
	case sig := <-signalCh:
		return awaitSupervisedExit(process, waitDone, signalCh, sig)
	case <-contextDone(ctx):
		return awaitSupervisedExit(process, waitDone, signalCh, superviseTerminationSignal())
	case <-timer.C:
		return forceSupervisedExit(process, waitDone, nil)
	}
}

func forceSupervisedExit(process *a3.Process, waitDone <-chan superviseResult, priorErr error) (superviseResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), superviseStopTimeout)
	defer cancel()
	killErr := process.Kill(ctx)
	select {
	case result := <-waitDone:
		return result, errors.Join(priorErr, killErr)
	case <-ctx.Done():
		return superviseResult{}, errors.Join(priorErr, killErr, ctx.Err())
	}
}

func finishSupervisedProcess(result superviseResult, inputErr error, handler *superviseHandler, stderr io.Writer) int {
	if err := handler.Err(); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	code, hasProcessStatus := supervisedProcessExitCode(result)
	if inputErr != nil && !expectedClosedPipe(inputErr) && (!hasProcessStatus || code == 0) {
		fmt.Fprintf(stderr, "forward supervised input: %v\n", inputErr)
		return 1
	}
	if !hasProcessStatus {
		if result.err != nil {
			fmt.Fprintln(stderr, result.err)
		}
		return 1
	}
	if result.err != nil && code == 0 {
		fmt.Fprintln(stderr, result.err)
		return 1
	}
	return code
}

func finishSupervisedStop(result superviseResult, inputErr, stopErr error, handler *superviseHandler, stderr io.Writer) int {
	code := finishSupervisedProcess(result, inputErr, handler, stderr)
	if stopErr != nil && code == 0 {
		return 1
	}
	return code
}

func supervisedProcessExitCode(result superviseResult) (int, bool) {
	if code, ok := superviseSignalExitCode(result.err); ok {
		return code, true
	}
	if result.result.ExitCode >= 0 {
		return result.result.ExitCode, true
	}
	return 0, false
}

func expectedClosedPipe(err error) bool {
	return errors.Is(err, io.ErrClosedPipe) || errors.Is(err, os.ErrClosed) || superviseExpectedPipeError(err)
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
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, err := io.WriteString(writer, event.Data); err != nil {
		h.err = errors.Join(h.err, err)
	}
}

func (*superviseHandler) Finished(context.Context, a3.Result) {}

func (h *superviseHandler) Err() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.err
}
