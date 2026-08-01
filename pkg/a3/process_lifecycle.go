package a3

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"syscall"
	"time"

	"github.com/grafana/a3/pkg/proc"
	"github.com/grafana/a3/pkg/proclog"
)

// Process is a live provider subprocess.
//
// Callers can consume raw Events, provider-neutral Stream events, send input to
// interactive providers, Stop the process, or Wait for the final Result. Process
// methods are safe to call from multiple goroutines unless a provider-specific
// transport documents otherwise.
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
	eventsClosed bool
	inputMu      sync.Mutex
	inputClosed  bool

	streamMu     sync.Mutex
	streamEvents []StreamEvent
	streamNotify chan struct{}
	streamClosed bool
	streamText   string

	mu          sync.Mutex
	result      Result
	waitErr     error
	protocolErr error
	finished    bool
	handlerCtx  context.Context
	stdout      bytes.Buffer
	stderr      bytes.Buffer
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
	spec, err := BuildCommand(req)
	if err != nil {
		return nil, err
	}
	if c.sem != nil {
		select {
		case c.sem <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	subprocess, err := c.runner.StartProcess(ctx, spec)
	if err != nil {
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
		result: Result{
			Provider:     req.Provider,
			Conversation: req.Conversation,
		},
	}
	process.result.ID = process.id
	if req.Provider == ProviderPi {
		process.piRPC = newPiRPCTransport(subprocess.Stdin(), process.emit, process.updatePiConversation, process.setProtocolError)
	}
	c.track(process)
	process.startHandler(ctx, startedAt)
	process.emit(Event{Type: EventStarted, Time: startedAt, Data: fmt.Sprintf("pid=%d pgid=%d", subprocess.PID(), subprocess.PGID())})
	_ = writeProcessState(c.StateDir, process, "running")
	process.capWG.Add(2)
	if process.piRPC != nil {
		go process.capturePiRPC(subprocess.Stdout())
	} else {
		go process.capture(subprocess.Stdout(), EventStdout)
	}
	go process.capture(subprocess.Stderr(), EventStderr)
	if process.piRPC != nil && req.Prompt != "" {
		if err := process.Send(ctx, req.Prompt); err != nil {
			process.piRPC.fail(fmt.Errorf("send initial pi prompt: %w", err))
		}
	}
	go process.wait()
	return process, nil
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

// Events returns the raw lifecycle and process-output event channel.
//
// The channel closes after the process exits and all captured output has been
// emitted. Prefer Stream for provider-neutral assistant text.
func (r *Process) Events() <-chan Event {
	return r.events
}

// Send writes input to the active provider and leaves input open.
//
// For stdin-based providers, text is normalized to end with a newline. Pi uses
// its JSONL RPC transport and sends later messages as steering prompts. Use
// SendAndClose for the final input.
func (r *Process) Send(ctx context.Context, text string) error {
	return r.send(ctx, text, false)
}

// SendAndClose writes the final input to the active provider and closes input.
//
// Pass an empty string to close input without sending more text.
func (r *Process) SendAndClose(ctx context.Context, text string) error {
	return r.send(ctx, text, true)
}

func (r *Process) send(ctx context.Context, text string, closeInput bool) error {
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-r.done:
		if text == "" && closeInput {
			return nil
		}
		return errors.New("process is finished")
	default:
	}
	r.inputMu.Lock()
	defer r.inputMu.Unlock()
	if r.inputClosed {
		return errors.New("process input is closed")
	}
	if r.piRPC != nil {
		if text != "" {
			if err := r.piRPC.Send(ctx, text); err != nil {
				return err
			}
		}
		if !closeInput {
			return nil
		}
		if err := r.piRPC.finishInput(); err != nil {
			return err
		}
		r.inputClosed = true
		return nil
	}
	if text != "" {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if _, err := r.proc.Stdin().Write([]byte(normalizeInput(text))); err != nil {
			return err
		}
	}
	if !closeInput {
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
	if err := r.proc.Kill(); err != nil {
		return err
	}
	if err := waitContext(ctx, r.done); err != nil {
		return err
	}
	return nil
}

func (r *Process) capture(reader interface{}, typ EventType) {
	defer r.capWG.Done()
	if rd, ok := reader.(interface{ Read([]byte) (int, error) }); ok {
		scanLines(rd, typ, r.emit)
	}
}

func (r *Process) capturePiRPC(reader interface{}) {
	defer r.capWG.Done()
	if rd, ok := reader.(interface{ Read([]byte) (int, error) }); ok {
		r.piRPC.Read(rd)
	}
}

func (r *Process) wait() {
	processErr := r.proc.Wait()
	r.capWG.Wait()
	if r.piRPC != nil && !r.piRPC.Completed() {
		r.piRPC.fail(errors.New("unexpected pi rpc EOF before session state was captured"))
	}
	finishedAt := time.Now()
	code := exitCodeFromError(processErr)
	var outputLogPaths map[string]string
	if logged, ok := r.proc.(interface{ OutputLogPaths() map[string]string }); ok {
		outputLogPaths = logged.OutputLogPaths()
	}
	r.mu.Lock()
	waitErr := errors.Join(processErr, r.protocolErr)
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
	if waitErr != nil {
		r.emit(Event{Type: EventExit, Time: finishedAt, Data: fmt.Sprintf("exit=%d error=%v", code, waitErr)})
	} else {
		r.emit(Event{Type: EventExit, Time: finishedAt, Data: "exit=0"})
	}
	r.finishHandler(result)
	_ = writeProcessState(r.stateDir, r, "exited")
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

func (r *Process) setProtocolError(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.protocolErr == nil {
		r.protocolErr = err
	}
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
	r.appendStreamFromEvent(ev)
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
