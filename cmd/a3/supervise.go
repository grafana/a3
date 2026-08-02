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
	superviseOutputQueueSize = 1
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

	handler := newSuperviseHandler(stdout, stderr)
	client, cleanup := a3.NewClient(
		a3.WithStateDir(cfg.stateDir),
		a3.WithMaxConcurrent(1),
		a3.WithOutputRetention(false),
		a3.WithHandler(handler),
	)
	defer handler.Cancel()
	defer func() {
		if err := cleanup(); err != nil {
			handler.report(stderr, "stop supervised command: %v\n", err)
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

	var inputErr error
	for {
		// A completed child is authoritative. Check it before entering a select
		// where a concurrent stdin pipe closure could otherwise win at random.
		select {
		case result := <-waitDone:
			handler.Drain(ctx, signalCh)
			return finishSupervisedProcess(result, inputErr, handler, stderr)
		default:
		}
		select {
		case result := <-waitDone:
			handler.Drain(ctx, signalCh)
			return finishSupervisedProcess(result, inputErr, handler, stderr)
		case err := <-inputDone:
			inputDone = nil
			if err == nil {
				continue
			}
			inputErr = err
			result, stopErr := awaitSupervisedExitAfterInput(ctx, process, waitDone, signalCh, handler)
			if stopErr != nil {
				handler.report(stderr, "stop supervised command: %v\n", stopErr)
			}
			handler.Drain(ctx, signalCh)
			return finishSupervisedStop(result, inputErr, stopErr, handler, stderr)
		case sig := <-signalCh:
			result, stopErr := awaitSupervisedExit(process, waitDone, signalCh, sig, handler)
			if stopErr != nil {
				handler.report(stderr, "stop supervised command: %v\n", stopErr)
			}
			handler.Drain(ctx, signalCh)
			return finishSupervisedStop(result, inputErr, stopErr, handler, stderr)
		case <-contextDone(ctx):
			result, stopErr := awaitSupervisedExit(process, waitDone, signalCh, superviseTerminationSignal(), handler)
			if stopErr != nil {
				handler.report(stderr, "stop supervised command: %v\n", stopErr)
			}
			handler.Drain(ctx, signalCh)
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

func awaitSupervisedExit(process *a3.Process, waitDone <-chan superviseResult, signalCh <-chan os.Signal, sig os.Signal, handler *superviseHandler) (superviseResult, error) {
	if err := process.Signal(sig); err != nil {
		return forceSupervisedExit(process, waitDone, err, handler)
	}
	timer := time.NewTimer(superviseStopTimeout)
	defer timer.Stop()
	select {
	case result := <-waitDone:
		handler.DrainUntil(nil, signalCh, timer.C)
		return result, nil
	case <-signalCh:
		return forceSupervisedExit(process, waitDone, nil, handler)
	case <-timer.C:
		return forceSupervisedExit(process, waitDone, nil, handler)
	}
}

func awaitSupervisedExitAfterInput(ctx context.Context, process *a3.Process, waitDone <-chan superviseResult, signalCh <-chan os.Signal, handler *superviseHandler) (superviseResult, error) {
	timer := time.NewTimer(superviseStopTimeout)
	defer timer.Stop()
	select {
	case result := <-waitDone:
		handler.DrainUntil(ctx, signalCh, timer.C)
		return result, nil
	case sig := <-signalCh:
		return awaitSupervisedExit(process, waitDone, signalCh, sig, handler)
	case <-contextDone(ctx):
		return awaitSupervisedExit(process, waitDone, signalCh, superviseTerminationSignal(), handler)
	case <-timer.C:
		return forceSupervisedExit(process, waitDone, nil, handler)
	}
}

func forceSupervisedExit(process *a3.Process, waitDone <-chan superviseResult, priorErr error, handler *superviseHandler) (superviseResult, error) {
	handler.Cancel()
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
		handler.report(stderr, "%v\n", err)
		return 1
	}
	code, hasProcessStatus := supervisedProcessExitCode(result)
	if inputErr != nil && !expectedClosedPipe(inputErr) && (!hasProcessStatus || code == 0) {
		handler.report(stderr, "forward supervised input: %v\n", inputErr)
		return 1
	}
	if !hasProcessStatus {
		if result.err != nil {
			handler.report(stderr, "%v\n", result.err)
		}
		return 1
	}
	if result.err != nil && code == 0 {
		handler.report(stderr, "%v\n", result.err)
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
	stdout *superviseOutput
	stderr *superviseOutput

	cancel     chan struct{}
	cancelOnce sync.Once
	mu         sync.Mutex
	err        error
}

func newSuperviseHandler(stdout, stderr io.Writer) *superviseHandler {
	h := &superviseHandler{cancel: make(chan struct{})}
	h.stdout = newSuperviseOutput("stdout", stdout, h.cancel, h.recordError)
	h.stderr = newSuperviseOutput("stderr", stderr, h.cancel, h.recordError)
	return h
}

func (*superviseHandler) Started(ctx context.Context, _ a3.ProcessInfo) context.Context {
	return ctx
}

func (h *superviseHandler) Event(_ context.Context, event a3.Event) {
	var output *superviseOutput
	switch event.Type {
	case a3.EventStdout:
		output = h.stdout
	case a3.EventStderr:
		output = h.stderr
	default:
		return
	}
	output.Send(event.Data)
}

func (h *superviseHandler) Finished(context.Context, a3.Result) {
	h.stdout.Close()
	h.stderr.Close()
}

func (h *superviseHandler) Cancel() {
	h.cancelOnce.Do(func() { close(h.cancel) })
}

func (h *superviseHandler) report(writer io.Writer, format string, args ...any) {
	select {
	case <-h.cancel:
		return
	default:
		fmt.Fprintf(writer, format, args...)
	}
}

func (h *superviseHandler) Wait() {
	h.waitOutput(h.stdout, nil, nil, nil)
	h.waitOutput(h.stderr, nil, nil, nil)
}

func (h *superviseHandler) Drain(ctx context.Context, signalCh <-chan os.Signal) {
	h.DrainUntil(ctx, signalCh, nil)
}

func (h *superviseHandler) DrainUntil(ctx context.Context, signalCh <-chan os.Signal, deadline <-chan time.Time) {
	h.waitOutput(h.stdout, ctx, signalCh, deadline)
	h.waitOutput(h.stderr, ctx, signalCh, deadline)
}

func (h *superviseHandler) waitOutput(output *superviseOutput, ctx context.Context, signalCh <-chan os.Signal, deadline <-chan time.Time) {
	select {
	case <-output.done:
	case <-h.cancel:
	case <-contextDone(ctx):
		h.Cancel()
	case <-signalCh:
		h.Cancel()
	case <-deadline:
		h.Cancel()
	}
}

func (h *superviseHandler) recordError(stream string, err error) {
	if err == nil {
		return
	}
	h.mu.Lock()
	h.err = errors.Join(h.err, fmt.Errorf("write supervised %s: %w", stream, err))
	h.mu.Unlock()
}

func (h *superviseHandler) Err() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.err
}

type superviseOutput struct {
	stream string
	writer io.Writer
	queue  chan string
	cancel <-chan struct{}
	done   chan struct{}
	close  sync.Once
	record func(string, error)
}

func newSuperviseOutput(stream string, writer io.Writer, cancel <-chan struct{}, record func(string, error)) *superviseOutput {
	if writer == nil {
		writer = io.Discard
	}
	output := &superviseOutput{
		stream: stream,
		writer: writer,
		queue:  make(chan string, superviseOutputQueueSize),
		cancel: cancel,
		done:   make(chan struct{}),
		record: record,
	}
	go output.run()
	return output
}

func (o *superviseOutput) Send(data string) {
	select {
	case <-o.cancel:
		return
	case <-o.done:
		return
	default:
	}
	select {
	case o.queue <- data:
	case <-o.cancel:
	case <-o.done:
	}
}

func (o *superviseOutput) Close() {
	o.close.Do(func() { close(o.queue) })
}

func (o *superviseOutput) run() {
	defer close(o.done)
	for {
		select {
		case <-o.cancel:
			return
		default:
		}
		select {
		case <-o.cancel:
			return
		case data, ok := <-o.queue:
			if !ok {
				return
			}
			if err := writeSupervisedOutput(o.writer, data); err != nil {
				o.record(o.stream, err)
				return
			}
		}
	}
}

func writeSupervisedOutput(writer io.Writer, data string) error {
	for len(data) > 0 {
		n, err := io.WriteString(writer, data)
		if n < 0 || n > len(data) {
			return fmt.Errorf("invalid write count %d", n)
		}
		data = data[n:]
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrNoProgress
		}
	}
	return nil
}
