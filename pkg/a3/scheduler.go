package a3

import (
	"context"
	"errors"
	"fmt"
	"syscall"
	"time"

	"github.com/grafana/a3/pkg/a3/internal/codexapp"
	"github.com/grafana/a3/pkg/proc"
	"github.com/grafana/a3/pkg/proclog"
)

const clientMaxQueueSize = 1000

type schedulerPhase uint8

const (
	schedulerQueued schedulerPhase = iota
	schedulerStarting
	schedulerRunning
	schedulerFinished
)

// Enqueue admits a provider request to the client's FIFO scheduler and returns
// its managed process immediately. Process startup failures are reported by
// Wait because the request may still be waiting when Enqueue returns.
func (c *Client) Enqueue(ctx context.Context, req Request) (*Process, error) {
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
	return c.enqueue(ctx, req, spec, true)
}

// EnqueueCommand admits spec exactly as supplied to the client's FIFO
// scheduler. It does not call the provider command builder, select a native
// provider protocol, or merge command fields from req into spec.
func (c *Client) EnqueueCommand(ctx context.Context, req Request, spec CommandSpec) (*Process, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return c.enqueue(ctx, requestSnapshot(req), commandSpecSnapshot(spec), false)
}

func (c *Client) enqueue(ctx context.Context, req Request, spec CommandSpec, native bool) (*Process, error) {
	runCtx, runCancel := context.WithCancel(context.WithoutCancel(ctx))
	supports := processSupport(req.Provider, native)
	process := &Process{
		Supports:     supports,
		id:           newProcessID(),
		req:          req,
		spec:         spec,
		native:       native,
		supports:     supports,
		stateDir:     c.stateDir,
		client:       c,
		handler:      c.handler,
		ownerCtx:     ctx,
		runCtx:       runCtx,
		runCancel:    runCancel,
		ready:        make(chan struct{}),
		events:       make(chan Event, 64),
		done:         make(chan struct{}),
		streamNotify: make(chan struct{}),
		streamActive: make(map[string]ActivityEvent),
		result: Result{
			ID:           "",
			Provider:     req.Provider,
			Conversation: req.ConversationID,
			ExitCode:     -1,
		},
	}
	process.result.ID = process.id

	c.mu.Lock()
	if c.cleaned {
		c.mu.Unlock()
		runCancel()
		return nil, ErrClientClosed
	}
	canStart := c.maxConcurrent <= 0 || c.active < c.maxConcurrent
	if !canStart && len(c.queue) >= clientMaxQueueSize {
		c.mu.Unlock()
		runCancel()
		return nil, ErrQueueFull
	}
	process.phase = schedulerQueued
	c.tracked[process] = struct{}{}
	c.queue = append(c.queue, process)
	process.appendProcessEvent(ProcessStateQueued, -1, time.Now())
	c.dispatchLocked()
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
	return process, nil
}

func processSupport(provider Provider, native bool) ProcessSupport {
	if !native {
		return ProcessSupport{Input: true}
	}
	return ProcessSupport{
		Interrupt: provider == ProviderCodex || provider == ProviderPi,
		Input:     provider != ProviderCodex,
	}
}

func (r *Process) cancelOwner() {
	r.markStopped()
	r.runCancel()
	if err := r.client.stopProcess(r, true); err != nil {
		r.setProtocolError(fmt.Errorf("cancel process owner: %w", err))
	}
}

func (c *Client) dispatchLocked() {
	for len(c.queue) > 0 && !c.cleaned && (c.maxConcurrent <= 0 || c.active < c.maxConcurrent) {
		process := c.queue[0]
		c.queue[0] = nil
		c.queue = c.queue[1:]
		process.phase = schedulerStarting
		c.active++
		go process.launch()
	}
}

func (c *Client) processFinished(process *Process) {
	c.mu.Lock()
	if process.phase == schedulerFinished {
		c.mu.Unlock()
		return
	}
	if process.phase == schedulerStarting || process.phase == schedulerRunning {
		c.active--
	}
	process.phase = schedulerFinished
	delete(c.tracked, process)
	c.dispatchLocked()
	c.mu.Unlock()
}

func (c *Client) stopProcess(process *Process, force bool) error {
	if !process.markStopped() {
		return nil
	}

	c.mu.Lock()
	switch process.phase {
	case schedulerQueued:
		for i, queued := range c.queue {
			if queued != process {
				continue
			}
			copy(c.queue[i:], c.queue[i+1:])
			c.queue[len(c.queue)-1] = nil
			c.queue = c.queue[:len(c.queue)-1]
			break
		}
		process.phase = schedulerFinished
		delete(c.tracked, process)
		c.mu.Unlock()
		process.finishBeforeStart(ErrStopped)
		return nil
	case schedulerStarting:
		process.runCancel()
		c.mu.Unlock()
		return nil
	case schedulerRunning:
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
	case schedulerFinished:
		c.mu.Unlock()
		return nil
	default:
		c.mu.Unlock()
		return nil
	}
}

func (r *Process) launch() {
	subprocess, err := r.client.runner.StartProcess(r.runCtx, r.spec)
	if err != nil {
		if r.wasStopped() {
			err = errors.Join(ErrStopped, err)
		}
		r.finishBeforeStart(err)
		return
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
	r.appendProcessEvent(ProcessStateRunning, -1, startedAt)

	if r.native && r.req.Provider == ProviderPi {
		r.piRPC = newPiRPCTransport(subprocess.Stdin(), r.emitPiTransportEvent, r.updatePiConversation, r.setProtocolError)
	}
	if r.native && r.req.Provider == ProviderCodex {
		r.configureCodex(subprocess)
	}

	r.startHandler(r.ownerCtx, startedAt)
	r.emit(Event{Type: EventStarted, Time: startedAt, Data: fmt.Sprintf("pid=%d pgid=%d", subprocess.PID(), subprocess.PGID())})
	if err := writeProcessState(r.stateDir, r, "running"); err != nil {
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
	if r.phase == schedulerStarting {
		r.phase = schedulerRunning
	}
	r.client.mu.Unlock()
	stopped := r.wasStopped()

	go r.wait()
	if stopped {
		if err := r.client.stopProcess(r, true); err != nil {
			r.setProtocolError(fmt.Errorf("stop process during startup: %w", err))
		}
	}
}

func (r *Process) configureCodex(subprocess proc.Process) {
	conversation, err := r.req.ConversationID.Get(ProviderCodex)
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

func (r *Process) finishBeforeStart(err error) {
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
	r.emit(Event{Type: EventExit, Time: finishedAt, Data: fmt.Sprintf("exit=-1 error=%v", err)})
	r.finishHandler(result)
	r.finishLifecycle()
}

func activityStatusForError(err error) ActivityStatus {
	if errors.Is(err, ErrStopped) {
		return ActivityStatusStopped
	}
	return ActivityStatusFailed
}

func (r *Process) markReady() {
	r.readyOnce.Do(func() { close(r.ready) })
}
