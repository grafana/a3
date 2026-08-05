package a3

import (
	"context"
	"errors"
	"fmt"
	"syscall"
	"time"

	"github.com/grafana/a3/internal/codexapp"
	"github.com/grafana/a3/pkg/proc"
	"github.com/grafana/a3/pkg/proclog"
)

type processPhase uint8

const (
	processStarting processPhase = iota
	processRunning
	processFinished
)

// Start launches a provider request immediately and returns its managed
// conversation. Startup failures are returned directly.
func (c *Client) Start(ctx context.Context, req Request) (*Conversation, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	req = requestSnapshot(req)
	spec, err := buildCommand(req)
	if err != nil {
		return nil, err
	}
	return c.start(ctx, req, spec, true)
}

// StartCommand launches spec without rebuilding it from provider fields. It
// does not select a native provider protocol or merge command fields from req
// into spec. Request.Instrumenter may wrap spec immediately before launch.
func (c *Client) StartCommand(ctx context.Context, req Request, spec CommandSpec) (*Conversation, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return c.start(ctx, requestSnapshot(req), commandSpecSnapshot(spec), false)
}

func (c *Client) start(ctx context.Context, req Request, spec CommandSpec, native bool) (*Conversation, error) {
	c.mu.Lock()
	cleaned := c.cleaned
	c.mu.Unlock()
	if cleaned {
		return nil, ErrClientClosed
	}

	if req.Instrumenter != nil {
		command, err := req.Instrumenter.Instrument(ctx, proc.Command{
			Path:    spec.Path,
			Args:    append([]string(nil), spec.Args...),
			Env:     append([]string(nil), spec.Env...),
			Workdir: spec.Workdir,
		})
		if err != nil {
			return nil, fmt.Errorf("instrument process command: %w", err)
		}
		spec = CommandSpec{
			Path:    command.Path,
			Args:    append([]string(nil), command.Args...),
			Env:     append([]string(nil), command.Env...),
			Workdir: command.Workdir,
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	runCtx, runCancel := context.WithCancel(context.WithoutCancel(ctx))
	supports := processSupport(req.Provider, native)
	process := &Conversation{
		Supports:     supports,
		id:           newConversationID(),
		req:          req,
		spec:         spec,
		native:       native,
		supports:     supports,
		stateDir:     c.stateDir,
		client:       c,
		hooks:        append([]ConversationHooks(nil), c.hooks...),
		ownerCtx:     ctx,
		runCtx:       runCtx,
		runCancel:    runCancel,
		ready:        make(chan struct{}),
		events:       make(chan Event, 64),
		done:         make(chan struct{}),
		streamNotify: make(chan struct{}),
		streamActive: make(map[string]ActivityEvent),
		result: Result{
			ID:               "",
			Provider:         req.Provider,
			ConversationRefs: req.ConversationRefs,
			ExitCode:         -1,
		},
	}
	process.result.ID = process.id

	c.mu.Lock()
	if c.cleaned {
		c.mu.Unlock()
		runCancel()
		return nil, ErrClientClosed
	}
	process.phase = processStarting
	c.tracked[process] = struct{}{}
	c.mu.Unlock()

	if ctx.Done() != nil {
		go func() {
			select {
			case <-ctx.Done():
				process.cancelOwner()
			case <-process.done:
			}
		}()
	}
	if err := process.launch(); err != nil {
		return nil, err
	}
	return process, nil
}

func processSupport(provider Provider, native bool) ConversationSupport {
	if !native {
		return ConversationSupport{Input: true}
	}
	return ConversationSupport{
		Interrupt: provider == Codex || provider == Pi,
		Input:     provider != Codex,
	}
}

func (r *Conversation) cancelOwner() {
	r.markStopped()
	r.runCancel()
	if err := r.client.stopProcess(r, true); err != nil {
		r.setProtocolError(fmt.Errorf("cancel process owner: %w", err))
	}
}

func (c *Client) processFinished(process *Conversation) {
	c.mu.Lock()
	if process.phase == processFinished {
		c.mu.Unlock()
		return
	}
	process.phase = processFinished
	delete(c.tracked, process)
	c.mu.Unlock()
}

func (c *Client) stopProcess(process *Conversation, force bool) error {
	if !process.markStopped() {
		return nil
	}

	c.mu.Lock()
	switch process.phase {
	case processStarting:
		process.runCancel()
		c.mu.Unlock()
		return nil
	case processRunning:
		c.mu.Unlock()
		protocolErr := process.prepareStop()
		process.mu.Lock()
		subprocess := process.proc
		process.mu.Unlock()
		if subprocess == nil {
			process.runCancel()
			return protocolErr
		}
		if force {
			return errors.Join(protocolErr, subprocess.Kill())
		}
		return errors.Join(protocolErr, subprocess.Signal(syscall.SIGTERM))
	case processFinished:
		c.mu.Unlock()
		return nil
	default:
		c.mu.Unlock()
		return nil
	}
}

func (r *Conversation) launch() error {
	subprocess, err := r.client.runner.StartProcess(r.runCtx, r.spec)
	if err != nil {
		if r.wasStopped() {
			err = errors.Join(ErrStopped, err)
		}
		r.finishBeforeStart(err)
		return err
	}
	if r.req.OutputLogDir != "" {
		subprocess = proclog.WrapProcess(r.runCtx, proc.Command{
			Path:    r.spec.Path,
			Args:    r.spec.Args,
			Env:     r.spec.Env,
			Workdir: r.spec.Workdir,
		}, subprocess, proclog.Recorder{Dir: r.req.OutputLogDir}, proclog.Metadata{
			Provider: string(r.req.Provider),
			ID:       r.id,
		})
	}

	startedAt := time.Now()
	r.mu.Lock()
	r.proc = subprocess
	r.startedAt = startedAt
	r.result.StartedAt = startedAt
	r.mu.Unlock()
	r.appendProcessEvent(ConversationStateRunning, -1, startedAt)

	if r.native && r.req.Provider == Pi {
		r.piRPC = newPiRPCTransport(subprocess.Stdin(), r.emitPiTransportEvent, r.updatePiConversation, r.setProtocolError)
	}
	if r.native && r.req.Provider == Codex {
		r.configureCodex(subprocess)
	}

	r.startHooks(r.ownerCtx, startedAt)
	r.emit(Event{Type: EventStarted, Time: startedAt, Data: fmt.Sprintf("pid=%d pgid=%d", subprocess.PID(), subprocess.PGID())})
	if err := writeConversationState(r.stateDir, r, "running"); err != nil {
		r.addStateError(fmt.Errorf("persist running process state: %w", err))
	}
	r.capWG.Add(2)
	if r.piRPC != nil {
		go r.capturePiRPC(subprocess.Stdout())
	} else if r.codexRPC != nil {
		go r.captureCodexRPC(subprocess.Stdout())
	} else {
		go r.capture(subprocess.Stdout(), EventStdout)
	}
	go r.capture(subprocess.Stderr(), EventStderr)

	if !r.wasStopped() && r.piRPC != nil && r.req.Prompt != "" {
		if err := r.piRPC.Send(r.runCtx, r.req.Prompt); err != nil {
			r.piRPC.fail(fmt.Errorf("send initial pi prompt: %w", err))
		}
	}
	if !r.wasStopped() && r.codexRPC != nil {
		if err := r.codexRPC.Start(); err != nil {
			r.setProtocolError(fmt.Errorf("start codex app-server protocol: %w", err))
			r.shutdownCodex()
		}
	}
	r.finishInputStartup()
	r.markReady()

	r.client.mu.Lock()
	if r.phase == processStarting {
		r.phase = processRunning
	}
	r.client.mu.Unlock()
	stopped := r.wasStopped()

	go r.wait()
	if stopped {
		if err := r.client.stopProcess(r, true); err != nil {
			r.setProtocolError(fmt.Errorf("stop process during startup: %w", err))
		}
	}
	return nil
}

func (r *Conversation) configureCodex(subprocess proc.Process) {
	conversation, err := r.req.ConversationRefs.Get(Codex)
	if err != nil {
		r.setProtocolError(err)
		return
	}
	r.codexRPC = codexapp.New(subprocess.Stdin(), codexapp.Config{
		Prompt:       r.req.Prompt,
		Workdir:      r.spec.Workdir,
		Conversation: conversation,
		Model:        r.req.Model,
		Sandbox:      string(r.req.Sandbox),
	}, codexapp.Callbacks{
		Text: func(event codexapp.Text) {
			r.appendStreamDelta(event.ID, event.Delta)
		},
		Activity:     r.appendCodexActivity,
		Conversation: r.updateCodexConversation,
		Complete:     r.completeCodex,
		Error: func(err error) {
			r.setProtocolError(err)
			r.shutdownCodex()
		},
	})
}

func (r *Conversation) finishBeforeStart(err error) {
	r.runCancel()
	r.settleActivities(activityStatusForError(err), time.Now())
	finishedAt := time.Now()
	r.mu.Lock()
	r.result.FinishedAt = finishedAt
	r.waitErr = err
	r.finished = true
	result := r.result
	r.mu.Unlock()
	r.markReady()
	r.finishProcessStream(err, result.ExitCode, finishedAt)
	r.finishLifecycle()
}

func activityStatusForError(err error) ActivityStatus {
	if errors.Is(err, ErrStopped) {
		return ActivityStatusStopped
	}
	return ActivityStatusFailed
}

func (r *Conversation) markReady() {
	r.readyOnce.Do(func() { close(r.ready) })
}
