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
	native    bool
	proc      proc.Process
	stateDir  string
	client    *Client
	handler   ProcessHandler
	ownerCtx  context.Context
	startedAt time.Time
	runCtx    context.Context
	runCancel context.CancelFunc
	ready     chan struct{}
	readyOnce sync.Once
	phase     schedulerPhase

	events       chan Event
	done         chan struct{}
	capWG        sync.WaitGroup
	piRPC        *piRPCTransport
	codexRPC     *codexapp.Runtime
	eventsClosed bool
	inputMu      sync.Mutex
	inputClosed  bool
	inputDone    bool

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

func (r *Process) pid() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.proc == nil {
		return 0
	}
	return r.proc.PID()
}

func (r *Process) pgid() int {
	r.mu.Lock()
	defer r.mu.Unlock()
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
	case <-r.ready:
	case <-r.done:
		return r.inputUnavailableError()
	case <-ctx.Done():
		return ctx.Err()
	}
	r.inputMu.Lock()
	defer r.inputMu.Unlock()
	if r.inputClosed {
		return errors.New("process input is closed")
	}
	r.mu.Lock()
	subprocess := r.proc
	finished := r.finished
	r.mu.Unlock()
	if subprocess == nil || finished {
		return r.inputUnavailableError()
	}
	if r.codexRPC != nil {
		return errors.New("process input is managed by the Codex runtime")
	}
	if r.piRPC != nil {
		return r.piRPC.Send(ctx, text)
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}
	_, err := subprocess.Stdin().Write([]byte(normalizeInput(text)))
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
	r.inputClosed = true
	select {
	case <-r.ready:
		return r.closeAttachedInputLocked()
	default:
		return nil
	}
}

func (r *Process) finishInputStartup() {
	r.inputMu.Lock()
	defer r.inputMu.Unlock()
	if r.inputClosed {
		if err := r.closeAttachedInputLocked(); err != nil {
			r.setProtocolError(fmt.Errorf("close provider input: %w", err))
		}
	}
	r.markReady()
}

func (r *Process) closeAttachedInputLocked() error {
	if r.inputDone {
		return nil
	}
	if r.codexRPC != nil {
		// The app-server runtime continues writing JSON-RPC requests throughout
		// the turn. Public input close is therefore logical for Codex.
		r.inputDone = true
		return nil
	}
	if r.piRPC != nil {
		if err := r.piRPC.finishInput(); err != nil {
			return err
		}
		r.inputDone = true
		return nil
	}
	r.mu.Lock()
	subprocess := r.proc
	r.mu.Unlock()
	if subprocess == nil {
		return r.inputUnavailableError()
	}
	if err := subprocess.Stdin().Close(); err != nil {
		return err
	}
	r.inputDone = true
	return nil
}

func (r *Process) inputUnavailableError() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.waitErr != nil {
		return r.waitErr
	}
	return errors.New("process is finished")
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
	select {
	case <-r.done:
		return nil
	default:
	}
	stopErr := r.client.stopProcess(r, false)
	waitErr := waitContext(ctx, r.done)
	return errors.Join(stopErr, waitErr)
}

// Kill forces the provider process to terminate and waits for it.
//
// Use Stop(true) unless the caller needs to control the wait context.
func (r *Process) Kill(ctx context.Context) error {
	select {
	case <-r.done:
		return nil
	default:
	}
	stopErr := r.client.stopProcess(r, true)
	waitErr := waitContext(ctx, r.done)
	return errors.Join(stopErr, waitErr)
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
	r.runCancel()
	r.markReady()
	close(r.done)
	r.closeEvents()
	r.closeStream()
	if r.client != nil {
		r.client.processFinished(r)
	}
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
	r.mu.Lock()
	subprocess := r.proc
	r.mu.Unlock()
	if subprocess == nil {
		return
	}
	if err := subprocess.Signal(syscall.SIGTERM); err != nil {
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
		Name:            r.req.Name,
		Provider:        r.req.Provider,
		ModelName:       r.modelName(),
		Prompt:          r.req.Prompt,
		Workdir:         r.spec.Workdir,
		OutputLogDir:    r.req.OutputLogDir,
		CommandPath:     r.spec.Path,
		CommandArgCount: len(r.spec.Args),
		StartedAt:       startedAt,
		UpdatedAt:       startedAt,
		PID:             r.pid(),
		PGID:            r.pgid(),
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
