package a3

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"syscall"
	"time"

	"github.com/grafana/a3/pkg/a3/internal/codexapp"
	"github.com/grafana/a3/pkg/proc"
	"github.com/grafana/a3/pkg/proclog"
)

// Process is a live provider subprocess.
//
// Callers can consume provider-neutral Stream events, write input to interactive
// providers, Stop the process, or Wait for the final Result. Raw lifecycle
// events are delivered through ProcessHandler. Process methods are safe to call
// from multiple goroutines unless a provider-specific transport documents
// otherwise.
type Process struct {
	id        string
	req       Request
	spec      CommandSpec
	proc      proc.Process
	stateDir  string
	taskName  string
	client    *Client
	handler   ProcessHandler
	startedAt time.Time

	events       chan Event
	done         chan struct{}
	capWG        sync.WaitGroup
	piRPC        *piRPCTransport
	codexRPC     *codexapp.Runtime
	eventsClosed bool
	inputMu      sync.Mutex
	inputClosed  bool

	streamMu          sync.Mutex
	streamEvents      []StreamEvent
	streamNotify      chan struct{}
	streamClosed      bool
	streamText        string
	streamTextID      string
	streamSegmentText string
	streamSegmentDone bool
	streamActive      map[string]ActivityEvent

	mu               sync.Mutex
	result           Result
	waitErr          error
	protocolErr      error
	captureErr       error
	stateErr         error
	finished         bool
	stopped          bool
	expectedShutdown bool
	handlerCtx       context.Context
	stdout           bytes.Buffer
	stderr           bytes.Buffer
}

// Start launches a provider process and returns the managed process.
//
// The returned process has an ID like a3-process-YYYYMMDDTHHMMSS-xxxxxxxxxxxx,
// where the timestamp is UTC and the suffix is 12 lowercase hex characters.
// The process starts streaming immediately and remains owned by the client until
// it exits or the client cleanup function stops it.
func (c *Client) Start(ctx context.Context, req Request) (*Process, error) {
	return c.start(ctx, req, "")
}

func (c *Client) start(ctx context.Context, req Request, taskName string) (*Process, error) {
	if err := c.clientClosedError(); err != nil {
		return nil, err
	}
	spec, err := BuildCommand(req)
	if err != nil {
		return nil, err
	}
	return c.startCommand(ctx, req, taskName, spec, true)
}

// StartCommand launches spec exactly as supplied and returns the managed process.
//
// Unlike Start, StartCommand does not call BuildCommand, select a native
// provider protocol, or merge command fields from req into spec. The request is
// retained for generic structured-output parsing, lifecycle handler metadata,
// logging policy, and Result metadata. The process otherwise uses the same
// client concurrency, tracking, cleanup, input, stop, and wait lifecycle.
func (c *Client) StartCommand(ctx context.Context, req Request, spec CommandSpec) (*Process, error) {
	return c.startCommand(ctx, req, "", spec, false)
}

func (c *Client) startCommand(ctx context.Context, req Request, taskName string, spec CommandSpec, nativeRuntime bool) (*Process, error) {
	if err := c.clientClosedError(); err != nil {
		return nil, err
	}
	req = requestSnapshot(req)
	spec = commandSpecSnapshot(spec)
	if c.sem != nil {
		select {
		case c.sem <- struct{}{}:
		case <-c.closed:
			return nil, ErrClientClosed
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	// Cleanup takes the write side of this lock before closing the client and
	// snapshotting tracked processes. Holding the read side across process start
	// and registration gives the race a clear outcome: this start is either owned
	// by cleanup or rejected as closed.
	c.lifecycleMu.RLock()
	if c.cleaned {
		c.lifecycleMu.RUnlock()
		c.release()
		return nil, ErrClientClosed
	}
	subprocess, err := c.runner.StartProcess(ctx, spec)
	if err != nil {
		c.lifecycleMu.RUnlock()
		c.release()
		return nil, err
	}
	processID := newProcessID()
	if req.OutputLogDir != "" {
		subprocess = proclog.WrapProcess(ctx, proc.Command{
			Path:    spec.Path,
			Args:    spec.Args,
			Env:     spec.Env,
			Workdir: spec.Workdir,
		}, subprocess, proclog.Recorder{Dir: req.OutputLogDir}, proclog.Metadata{
			Provider: string(req.Provider),
			ID:       processID,
		})
	}
	startedAt := time.Now()
	process := &Process{
		id:           processID,
		req:          req,
		spec:         spec,
		proc:         subprocess,
		stateDir:     c.StateDir,
		taskName:     taskName,
		client:       c,
		handler:      c.handler,
		startedAt:    startedAt,
		events:       make(chan Event, 64),
		done:         make(chan struct{}),
		streamNotify: make(chan struct{}),
		streamActive: make(map[string]ActivityEvent),
		result: Result{
			Provider:     req.Provider,
			Conversation: req.Conversation,
		},
	}
	process.result.ID = process.id
	if nativeRuntime && req.Provider == ProviderPi {
		process.piRPC = newPiRPCTransport(subprocess.Stdin(), process.emitPiTransportEvent, process.updatePiConversation, process.setProtocolError)
	}
	if nativeRuntime && req.Provider == ProviderCodex {
		conversation, err := req.Conversation.Get(ProviderCodex)
		if err != nil {
			killErr := subprocess.Kill()
			c.lifecycleMu.RUnlock()
			c.release()
			return nil, errors.Join(err, killErr)
		}
		process.codexRPC = codexapp.New(subprocess.Stdin(), codexapp.Config{
			Prompt:       req.Prompt,
			Workdir:      spec.Workdir,
			Conversation: conversation,
		}, codexapp.Callbacks{
			Text: func(event codexapp.Text) {
				process.appendStreamDelta(event.ID, event.Delta)
			},
			Activity:     process.appendCodexActivity,
			Conversation: process.updateCodexConversation,
			Complete:     process.completeCodex,
			Error: func(err error) {
				process.setProtocolError(err)
				process.shutdownCodex()
			},
		})
	}
	c.track(process)
	c.lifecycleMu.RUnlock()
	process.startHandler(ctx, startedAt)
	process.emit(Event{Type: EventStarted, Time: startedAt, Data: fmt.Sprintf("pid=%d pgid=%d", subprocess.PID(), subprocess.PGID())})
	if err := writeProcessState(c.StateDir, process, "running"); err != nil {
		process.addStateError(fmt.Errorf("persist running process state: %w", err))
	}
	process.capWG.Add(2)
	if process.piRPC != nil {
		go process.capturePiRPC(subprocess.Stdout())
	} else if process.codexRPC != nil {
		go process.captureCodexRPC(subprocess.Stdout())
	} else {
		go process.capture(subprocess.Stdout(), EventStdout)
	}
	go process.capture(subprocess.Stderr(), EventStderr)
	if process.piRPC != nil && req.Prompt != "" {
		if err := process.writeInput(ctx, req.Prompt); err != nil {
			process.piRPC.fail(fmt.Errorf("send initial pi prompt: %w", err))
		}
	}
	if process.codexRPC != nil {
		if err := process.codexRPC.Start(); err != nil {
			process.setProtocolError(fmt.Errorf("start codex app-server protocol: %w", err))
			process.shutdownCodex()
		}
	}
	go process.wait()
	go func() {
		select {
		case <-ctx.Done():
			process.markStopped()
		case <-process.done:
		}
	}()
	return process, nil
}

func (c *Client) clientClosedError() error {
	c.lifecycleMu.RLock()
	defer c.lifecycleMu.RUnlock()
	if c.cleaned {
		return ErrClientClosed
	}
	return nil
}

func requestSnapshot(req Request) Request {
	req.ExtraArgs = append([]string(nil), req.ExtraArgs...)
	req.Env = append([]string(nil), req.Env...)
	req.O11y.Tags = append([]string(nil), req.O11y.Tags...)
	return req
}

func commandSpecSnapshot(spec CommandSpec) CommandSpec {
	spec.Args = append([]string(nil), spec.Args...)
	spec.Env = append([]string(nil), spec.Env...)
	return spec
}

// ID returns the durable process identifier.
//
// Process IDs look like a3-process-YYYYMMDDTHHMMSS-xxxxxxxxxxxx, where the
// timestamp is UTC and the suffix is 12 lowercase hex characters.
func (r *Process) ID() string {
	return r.id
}

// PID returns the provider process ID, or 0 when no process is attached.
func (r *Process) PID() int {
	if r.proc == nil {
		return 0
	}
	return r.proc.PID()
}

// PGID returns the provider process group ID, or 0 when no process is attached.
func (r *Process) PGID() int {
	if r.proc == nil {
		return 0
	}
	return r.proc.PGID()
}

func (r *Process) eventStream() <-chan Event {
	return r.events
}

// Input returns a writer for provider input.
//
// Write sends input and leaves input open for later writes. Close marks input
// complete without stopping the process. For stdin-based providers, each write
// is normalized to end with a newline. Pi uses its JSONL RPC transport and sends
// each write as a steering prompt.
func (r *Process) Input() io.WriteCloser {
	return processInput{process: r}
}

type processInput struct {
	process *Process
}

func (i processInput) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if err := i.process.writeInput(context.Background(), string(p)); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (i processInput) Close() error {
	return i.process.closeInput()
}

func (r *Process) writeInput(ctx context.Context, text string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-r.done:
		return errors.New("process is finished")
	default:
	}
	r.inputMu.Lock()
	defer r.inputMu.Unlock()
	if r.inputClosed {
		return errors.New("process input is closed")
	}
	if r.piRPC != nil {
		return r.piRPC.Send(ctx, text)
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}
	_, err := r.proc.Stdin().Write([]byte(normalizeInput(text)))
	return err
}

func (r *Process) closeInput() error {
	select {
	case <-r.done:
		return nil
	default:
	}
	r.inputMu.Lock()
	defer r.inputMu.Unlock()
	if r.inputClosed {
		return nil
	}
	if r.piRPC != nil {
		if err := r.piRPC.finishInput(); err != nil {
			return err
		}
		r.inputClosed = true
		return nil
	}
	if err := r.proc.Stdin().Close(); err != nil {
		return err
	}
	r.inputClosed = true
	return nil
}

// Wait blocks until the process finishes or ctx is canceled.
//
// Canceling ctx stops waiting only; it does not stop the provider process. The
// returned result includes captured output and the assembled assistant
// message when the process completes.
func (r *Process) Wait(ctx context.Context) (Result, error) {
	if err := waitContext(ctx, r.done); err != nil {
		return Result{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.result, r.waitErr
}

// Shutdown asks the provider process to terminate gracefully and waits for it.
//
// Use Stop(false) unless the caller needs to control the wait context.
func (r *Process) Shutdown(ctx context.Context) error {
	if err := r.prepareStop(); err != nil {
		return err
	}
	if err := r.proc.Signal(syscall.SIGTERM); err != nil {
		return err
	}
	if err := waitContext(ctx, r.done); err != nil {
		return err
	}
	return nil
}

// Kill forces the provider process to terminate and waits for it.
//
// Use Stop(true) unless the caller needs to control the wait context.
func (r *Process) Kill(ctx context.Context) error {
	if err := r.prepareStop(); err != nil {
		return err
	}
	if err := r.proc.Kill(); err != nil {
		return err
	}
	if err := waitContext(ctx, r.done); err != nil {
		return err
	}
	return nil
}

func (r *Process) capture(reader io.Reader, typ EventType) {
	defer r.capWG.Done()
	if err := scanLines(reader, typ, r.emit); err != nil {
		r.setCaptureError(fmt.Errorf("capture %s: %w", typ, err))
	}
}

func (r *Process) capturePiRPC(reader interface{}) {
	defer r.capWG.Done()
	if rd, ok := reader.(interface{ Read([]byte) (int, error) }); ok {
		if err := scanLines(rd, EventStdout, func(event Event) {
			r.emit(event)
			r.piRPC.HandleLine(event.Data)
		}); err != nil {
			r.setCaptureError(fmt.Errorf("capture %s: %w", EventStdout, err))
		}
	}
}

func (r *Process) emitPiTransportEvent(event Event) {
	// Stdout is captured from the JSONL transport before HandleLine. Pi's
	// semantic message callback is intentionally not captured a second time.
	if event.Type == EventStdout {
		return
	}
	r.emit(event)
}

func (r *Process) captureCodexRPC(reader io.Reader) {
	defer r.capWG.Done()
	err := scanLines(reader, EventStdout, func(event Event) {
		r.emit(event)
		r.codexRPC.HandleLine(event.Data)
	})
	if err != nil {
		r.setCaptureError(fmt.Errorf("capture %s: %w", EventStdout, err))
	}
}

func (r *Process) wait() {
	processErr := r.proc.Wait()
	r.capWG.Wait()
	if r.piRPC != nil && !r.piRPC.Completed() {
		r.piRPC.fail(errors.New("unexpected pi rpc EOF before session state was captured"))
	}
	if r.codexRPC != nil && !r.codexRPC.Completed() && !r.wasStopped() {
		r.setProtocolError(errors.New("unexpected codex app-server EOF before turn completion"))
	}
	activityStatus := ActivityStatusCompleted
	if r.wasStopped() {
		activityStatus = ActivityStatusStopped
	} else {
		r.mu.Lock()
		failed := processErr != nil || r.protocolErr != nil || r.captureErr != nil || r.stateErr != nil
		r.mu.Unlock()
		if failed {
			activityStatus = ActivityStatusFailed
		}
	}
	r.settleActivities(activityStatus, time.Now())
	finishedAt := time.Now()
	code := exitCodeFromError(processErr)
	var outputLogPaths map[string]string
	if logged, ok := r.proc.(interface{ OutputLogPaths() map[string]string }); ok {
		outputLogPaths = logged.OutputLogPaths()
	}
	r.mu.Lock()
	if r.expectedShutdown || r.stopped {
		processErr = nil
	}
	waitErr := errors.Join(processErr, r.protocolErr, r.captureErr, r.stateErr)
	if r.stopped {
		waitErr = errors.Join(ErrStopped, r.captureErr, r.stateErr)
	}
	r.result.Message = r.streamMessage()
	r.result.Output = r.stdout.String()
	r.result.Stderr = r.stderr.String()
	r.result.ExitCode = code
	r.result.StartedAt = r.startedAt
	r.result.FinishedAt = finishedAt
	r.result.Duration = processDuration(r.startedAt, finishedAt)
	r.result.OutputLogPaths = outputLogPaths
	r.waitErr = waitErr
	r.finished = true
	result := r.result
	r.mu.Unlock()
	if err := writeProcessState(r.stateDir, r, "exited"); err != nil {
		r.mu.Lock()
		r.stateErr = errors.Join(r.stateErr, fmt.Errorf("persist exited process state: %w", err))
		if r.stopped {
			r.waitErr = errors.Join(ErrStopped, r.captureErr, r.stateErr)
		} else {
			r.waitErr = errors.Join(r.waitErr, r.stateErr)
		}
		waitErr = r.waitErr
		result = r.result
		r.mu.Unlock()
	}
	if waitErr != nil {
		r.emit(Event{Type: EventExit, Time: finishedAt, Data: fmt.Sprintf("exit=%d error=%v", code, waitErr)})
	} else {
		r.emit(Event{Type: EventExit, Time: finishedAt, Data: "exit=0"})
	}
	r.finishHandler(result)
	if r.client != nil {
		r.client.untrack(r)
		r.client.release()
	}
	close(r.done)
	r.closeEvents()
	r.closeStream()
}

func (r *Process) updatePiConversation(sessionID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	conversation, err := r.result.Conversation.WithProvider(ProviderPi, sessionID)
	if err != nil {
		return err
	}
	r.result.Conversation = conversation
	return nil
}

func (r *Process) updateCodexConversation(threadID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	conversation, err := r.result.Conversation.WithProvider(ProviderCodex, threadID)
	if err != nil {
		return err
	}
	r.result.Conversation = conversation
	return nil
}

func (r *Process) appendCodexActivity(event codexapp.Activity) {
	r.appendActivityAtCurrentText(ActivityEvent{
		ID: "codex:" + event.ID, Kind: ActivityKind(event.Kind), Status: ActivityStatus(event.Status),
		Label: event.Label, Detail: event.Detail, Time: time.Now(),
	})
}

func (r *Process) completeCodex(completion codexapp.Completion) {
	externallyStopped := r.wasStopped()
	if completion.Err != nil {
		r.setProtocolError(completion.Err)
	}
	if completion.Status == string(ActivityStatusStopped) {
		r.markStopped()
	}
	if externallyStopped {
		return
	}
	r.shutdownCodex()
}

func (r *Process) prepareStop() error {
	r.markStopped()
	if r.codexRPC == nil {
		return nil
	}
	if err := r.codexRPC.Stop(); err != nil {
		r.setProtocolError(fmt.Errorf("interrupt codex turn: %w", err))
		return err
	}
	return nil
}

func (r *Process) shutdownCodex() {
	r.mu.Lock()
	if r.expectedShutdown {
		r.mu.Unlock()
		return
	}
	r.expectedShutdown = true
	r.mu.Unlock()
	if err := r.proc.Signal(syscall.SIGTERM); err != nil {
		r.setProtocolError(fmt.Errorf("stop codex app-server: %w", err))
	}
}

func (r *Process) addStateError(err error) {
	r.mu.Lock()
	r.stateErr = errors.Join(r.stateErr, err)
	r.mu.Unlock()
}

func (r *Process) markStopped() {
	r.mu.Lock()
	r.stopped = true
	r.mu.Unlock()
}

func (r *Process) wasStopped() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stopped
}

func (r *Process) setProtocolError(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.protocolErr == nil {
		r.protocolErr = err
	}
}

func (r *Process) setCaptureError(err error) {
	if err == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.captureErr = errors.Join(r.captureErr, err)
}

func processDuration(startedAt, finishedAt time.Time) time.Duration {
	if startedAt.IsZero() || finishedAt.IsZero() || finishedAt.Before(startedAt) {
		return 0
	}
	return finishedAt.Sub(startedAt)
}

func (r *Process) emit(ev Event) {
	r.mu.Lock()
	if r.eventsClosed {
		r.mu.Unlock()
		return
	}
	switch ev.Type {
	case EventStdout:
		r.stdout.WriteString(ev.Data)
		r.stdout.WriteByte('\n')
	case EventStderr:
		r.stderr.WriteString(ev.Data)
		r.stderr.WriteByte('\n')
	}
	select {
	case r.events <- ev:
	default:
	}
	r.mu.Unlock()
	if r.codexRPC == nil {
		r.appendStreamFromEvent(ev)
	}
	r.eventHandler(ev)
}

func (r *Process) closeEvents() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.eventsClosed {
		return
	}
	r.eventsClosed = true
	close(r.events)
}

// Err returns the final process error after the process has finished.
//
// It returns an error while the process is still active. Non-zero provider exits
// are reported here and by Wait.
func (r *Process) Err() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.finished {
		return errors.New("process still active")
	}
	return r.waitErr
}

// Stop asks the provider process to finish and waits until it has exited.
//
// Stop(false) sends a graceful termination signal. Stop(true) forces the
// process to quit. A completed process returns nil; otherwise the error reports a
// failed signal or kill request.
func (r *Process) Stop(force bool) error {
	select {
	case <-r.done:
		return nil
	default:
	}
	if force {
		return r.Kill(context.Background())
	}
	return r.Shutdown(context.Background())
}

func (r *Process) startHandler(ctx context.Context, startedAt time.Time) {
	if r.handler == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	baseCtx := context.WithoutCancel(ctx)
	info := ProcessInfo{
		ID:              r.id,
		Name:            r.taskName,
		Provider:        r.req.Provider,
		ModelName:       r.modelName(),
		Prompt:          r.req.Prompt,
		Workdir:         r.spec.Workdir,
		OutputLogDir:    r.req.OutputLogDir,
		CommandPath:     r.spec.Path,
		CommandArgCount: len(r.spec.Args),
		StartedAt:       startedAt,
		UpdatedAt:       startedAt,
		PID:             r.PID(),
		PGID:            r.PGID(),
		Status:          "running",
		Conversation:    r.req.Conversation,
	}
	r.handlerCtx = safeStarted(r.handler, baseCtx, info)
}

func (r *Process) eventHandler(ev Event) {
	if r.handler == nil {
		return
	}
	safeEvent(r.handler, r.handlerContext(), ev)
}

func (r *Process) finishHandler(result Result) {
	if r.handler == nil {
		return
	}
	safeFinished(r.handler, r.handlerContext(), result)
}

func (r *Process) handlerContext() context.Context {
	if r.handlerCtx != nil {
		return r.handlerCtx
	}
	return context.Background()
}
