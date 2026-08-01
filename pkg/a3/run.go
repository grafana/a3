package a3

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"syscall"
	"time"

	"github.com/grafana/a3/pkg/cess"
	"github.com/grafana/a3/pkg/cesslog"
)

// Run is a live provider subprocess.
//
// Callers can consume raw Events, provider-neutral Stream events, send input to
// interactive providers, Stop the process, or Wait for the final Response. Run
// methods are safe to call from multiple goroutines unless a provider-specific
// transport documents otherwise.
type Run struct {
	id        string
	req       Request
	spec      CommandSpec
	proc      process
	stateDir  string
	taskName  string
	client    *Client
	handler   RunHandler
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
	runCtx      context.Context
	stdout      bytes.Buffer
	stderr      bytes.Buffer
}

// Start launches a provider process and returns the live run.
//
// The returned run has an a3-job-prefixed ID, starts streaming immediately, and
// remains owned by the client until it exits or the client cleanup function
// stops it.
func (c *Client) Start(ctx context.Context, req Request) (*Run, error) {
	return c.start(ctx, req, "")
}

func (c *Client) start(ctx context.Context, req Request, taskName string) (*Run, error) {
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
	proc, err := c.runner.StartProcess(ctx, spec)
	if err != nil {
		c.release()
		return nil, err
	}
	runID := newRunID()
	if req.OutputLogDir != "" {
		proc = cesslog.WrapProcess(ctx, cess.Command{
			Path:    spec.Path,
			Args:    spec.Args,
			Env:     spec.Env,
			Workdir: spec.Workdir,
		}, proc, cesslog.Recorder{Dir: req.OutputLogDir}, cesslog.Metadata{
			Provider: string(req.Provider),
			RunID:    runID,
		})
	}
	startedAt := time.Now()
	run := &Run{
		id:           runID,
		req:          req,
		spec:         spec,
		proc:         proc,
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
	run.result.RunID = run.id
	if req.Provider == ProviderPi {
		run.piRPC = newPiRPCTransport(proc.Stdin(), run.emit, run.updatePiConversation, run.setProtocolError)
	}
	c.track(run)
	run.startHandler(ctx, startedAt)
	run.emit(Event{Type: EventStarted, Time: startedAt, Data: fmt.Sprintf("pid=%d pgid=%d", proc.PID(), proc.PGID())})
	_ = writeRunState(c.StateDir, run, "running")
	run.capWG.Add(2)
	if run.piRPC != nil {
		go run.capturePiRPC(proc.Stdout())
	} else {
		go run.capture(proc.Stdout(), EventStdout)
	}
	go run.capture(proc.Stderr(), EventStderr)
	if run.piRPC != nil && req.Prompt != "" {
		if err := run.Send(ctx, Message{Text: req.Prompt, More: true}); err != nil {
			run.piRPC.fail(fmt.Errorf("send initial pi prompt: %w", err))
		}
	}
	go run.wait()
	return run, nil
}

// ID returns the a3-job-prefixed durable run identifier.
func (r *Run) ID() string {
	return r.id
}

// PID returns the provider process ID, or 0 when no process is attached.
func (r *Run) PID() int {
	if r.proc == nil {
		return 0
	}
	return r.proc.PID()
}

// PGID returns the provider process group ID, or 0 when no process is attached.
func (r *Run) PGID() int {
	if r.proc == nil {
		return 0
	}
	return r.proc.PGID()
}

// Events returns the raw lifecycle and process-output event channel.
//
// The channel closes after the run exits and all captured output has been
// emitted. Prefer Stream for provider-neutral assistant text.
func (r *Run) Events() <-chan Event {
	return r.events
}

// Send writes one message to the active provider.
//
// For stdin-based providers, Text is normalized to end with a newline. Pi uses
// its JSONL RPC transport and sends later messages as steering prompts. The
// zero value for Message is a final empty message, closing provider input.
func (r *Run) Send(ctx context.Context, msg Message) error {
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-r.done:
		if msg.Text == "" && !msg.More {
			return nil
		}
		return errors.New("run is finished")
	default:
	}
	r.inputMu.Lock()
	defer r.inputMu.Unlock()
	if r.inputClosed {
		return errors.New("run input is closed")
	}
	if r.piRPC != nil {
		if msg.Text != "" {
			if err := r.piRPC.Send(ctx, msg); err != nil {
				return err
			}
		}
		if msg.More {
			return nil
		}
		if err := r.piRPC.finishInput(); err != nil {
			return err
		}
		r.inputClosed = true
		return nil
	}
	if msg.Text != "" {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if _, err := r.proc.Stdin().Write([]byte(normalizeInput(msg.Text))); err != nil {
			return err
		}
	}
	if msg.More {
		return nil
	}
	if err := r.proc.Stdin().Close(); err != nil {
		return err
	}
	r.inputClosed = true
	return nil
}

// Wait blocks until the run finishes or ctx is canceled.
//
// Canceling ctx stops waiting only; it does not stop the provider process. The
// returned response includes captured output and the assembled assistant
// message when the run completes.
func (r *Run) Wait(ctx context.Context) (Result, error) {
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
func (r *Run) Shutdown(ctx context.Context) error {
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
func (r *Run) Kill(ctx context.Context) error {
	if err := r.proc.Kill(); err != nil {
		return err
	}
	if err := waitContext(ctx, r.done); err != nil {
		return err
	}
	return nil
}

func (r *Run) capture(reader interface{}, typ EventType) {
	defer r.capWG.Done()
	if rd, ok := reader.(interface{ Read([]byte) (int, error) }); ok {
		scanLines(rd, typ, r.emit)
	}
}

func (r *Run) capturePiRPC(reader interface{}) {
	defer r.capWG.Done()
	if rd, ok := reader.(interface{ Read([]byte) (int, error) }); ok {
		r.piRPC.Read(rd)
	}
}

func (r *Run) wait() {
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
	r.result.Duration = runDuration(r.startedAt, finishedAt)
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
	_ = writeRunState(r.stateDir, r, "exited")
	if r.client != nil {
		r.client.untrack(r)
		r.client.release()
	}
	close(r.done)
	r.closeEvents()
	r.closeStream()
}

func (r *Run) updatePiConversation(sessionID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	conversation, err := r.result.Conversation.WithProvider(ProviderPi, sessionID)
	if err != nil {
		return err
	}
	r.result.Conversation = conversation
	return nil
}

func (r *Run) setProtocolError(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.protocolErr == nil {
		r.protocolErr = err
	}
}

func runDuration(startedAt, finishedAt time.Time) time.Duration {
	if startedAt.IsZero() || finishedAt.IsZero() || finishedAt.Before(startedAt) {
		return 0
	}
	return finishedAt.Sub(startedAt)
}

func (r *Run) emit(ev Event) {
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

func (r *Run) closeEvents() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.eventsClosed {
		return
	}
	r.eventsClosed = true
	close(r.events)
}

// Err returns the final run error after the run has finished.
//
// It returns an error while the run is still active. Non-zero provider exits
// are reported here and by Wait.
func (r *Run) Err() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.finished {
		return errors.New("run still active")
	}
	return r.waitErr
}

// Stop asks the provider process to finish and waits until it has exited.
//
// Stop(false) sends a graceful termination signal. Stop(true) forces the
// process to quit. A completed run returns nil; otherwise the error reports a
// failed signal or kill request.
func (r *Run) Stop(force bool) error {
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

func (r *Run) startHandler(ctx context.Context, startedAt time.Time) {
	if r.handler == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	baseCtx := context.WithoutCancel(ctx)
	info := RunInfo{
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
	r.runCtx = safeRunStarted(r.handler, baseCtx, info)
}

func (r *Run) eventHandler(ev RunEvent) {
	if r.handler == nil {
		return
	}
	safeRunEvent(r.handler, r.handlerContext(), ev)
}

func (r *Run) finishHandler(result RunResult) {
	if r.handler == nil {
		return
	}
	safeRunFinished(r.handler, r.handlerContext(), result)
}

func (r *Run) handlerContext() context.Context {
	if r.runCtx != nil {
		return r.runCtx
	}
	return context.Background()
}
