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

	events chan Event
	done   chan struct{}
	capWG  sync.WaitGroup

	mu       sync.Mutex
	result   Result
	waitErr  error
	finished bool
	runCtx   context.Context
	stdout   bytes.Buffer
	stderr   bytes.Buffer
}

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
		id:        runID,
		req:       req,
		spec:      spec,
		proc:      proc,
		stateDir:  c.StateDir,
		taskName:  taskName,
		client:    c,
		handler:   c.handler,
		startedAt: startedAt,
		events:    make(chan Event, 64),
		done:      make(chan struct{}),
		result: Result{
			Provider:     req.Provider,
			Conversation: req.Conversation,
		},
	}
	run.result.RunID = run.id
	c.track(run)
	run.startHandler(ctx, startedAt)
	run.emit(Event{Type: EventStarted, Time: startedAt, Data: fmt.Sprintf("pid=%d pgid=%d", proc.PID(), proc.PGID())})
	_ = writeRunState(c.StateDir, run, "running")
	run.capWG.Add(2)
	go run.capture(proc.Stdout(), EventStdout)
	go run.capture(proc.Stderr(), EventStderr)
	go run.wait()
	return run, nil
}

func (r *Run) ID() string {
	return r.id
}

func (r *Run) PID() int {
	if r.proc == nil {
		return 0
	}
	return r.proc.PID()
}

func (r *Run) PGID() int {
	if r.proc == nil {
		return 0
	}
	return r.proc.PGID()
}

func (r *Run) Events() <-chan Event {
	return r.events
}

func (r *Run) Send(ctx context.Context, msg Message) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}
	_, err := r.proc.Stdin().Write([]byte(normalizeInput(msg.Text)))
	return err
}

func (r *Run) closeInput() error {
	return r.proc.Stdin().Close()
}

func (r *Run) CloseInput() error {
	return r.closeInput()
}

func (r *Run) Wait(ctx context.Context) (Result, error) {
	if err := waitContext(ctx, r.done); err != nil {
		return Result{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.result, r.waitErr
}

func (r *Run) Shutdown(ctx context.Context) error {
	if err := r.proc.Signal(syscall.SIGTERM); err != nil {
		return err
	}
	if err := waitContext(ctx, r.done); err != nil {
		return err
	}
	return nil
}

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

func (r *Run) wait() {
	err := r.proc.Wait()
	r.capWG.Wait()
	finishedAt := time.Now()
	code := exitCodeFromError(err)
	var outputLogPaths map[string]string
	if logged, ok := r.proc.(interface{ OutputLogPaths() map[string]string }); ok {
		outputLogPaths = logged.OutputLogPaths()
	}
	r.mu.Lock()
	r.result.Output = r.stdout.String()
	r.result.Stderr = r.stderr.String()
	r.result.ExitCode = code
	r.result.StartedAt = r.startedAt
	r.result.FinishedAt = finishedAt
	r.result.Duration = runDuration(r.startedAt, finishedAt)
	r.result.OutputLogPaths = outputLogPaths
	r.waitErr = err
	r.finished = true
	result := r.result
	r.mu.Unlock()
	if err != nil {
		r.emit(Event{Type: EventExit, Time: finishedAt, Data: fmt.Sprintf("exit=%d error=%v", code, err)})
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
	close(r.events)
}

func runDuration(startedAt, finishedAt time.Time) time.Duration {
	if startedAt.IsZero() || finishedAt.IsZero() || finishedAt.Before(startedAt) {
		return 0
	}
	return finishedAt.Sub(startedAt)
}

func (r *Run) emit(ev Event) {
	r.mu.Lock()
	switch ev.Type {
	case EventStdout:
		r.stdout.WriteString(ev.Data)
		r.stdout.WriteByte('\n')
	case EventStderr:
		r.stderr.WriteString(ev.Data)
		r.stderr.WriteByte('\n')
	}
	r.mu.Unlock()
	select {
	case r.events <- ev:
	default:
	}
	r.eventHandler(ev)
}

func (r *Run) Err() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.finished {
		return errors.New("run still active")
	}
	return r.waitErr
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
