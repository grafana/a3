package a3

import (
	"context"
	"errors"
	"fmt"
	"syscall"
	"time"

	"github.com/grafana/a3/internal/providers"
	providerclaude "github.com/grafana/a3/internal/providers/claude"
	providercodex "github.com/grafana/a3/internal/providers/codex"
	providerpi "github.com/grafana/a3/internal/providers/pi"
	"github.com/grafana/a3/pkg/proc"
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
	if err := validateInteractionMode(req.Interactions, req.Provider, true); err != nil {
		return nil, err
	}
	spec, err := buildCommand(req)
	if err != nil {
		return nil, err
	}
	return c.start(ctx, req, spec, true)
}

// StartCommand launches spec without rebuilding it from provider fields. It
// does not select a native provider protocol or merge command fields from req
// into spec.
func (c *Client) StartCommand(ctx context.Context, req Request, spec CommandSpec) (*Conversation, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateInteractionMode(req.Interactions, req.Provider, false); err != nil {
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

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	runCtx, runCancel := context.WithCancel(context.WithoutCancel(ctx))
	capabilities := processCapabilities(req, native)
	process := &Conversation{
		Capabilities: capabilities,
		id:           newConversationID(),
		req:          req,
		spec:         spec,
		native:       native,
		capabilities: capabilities,
		client:       c,
		hooks:        append([]Hook(nil), c.hooks...),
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
			Continuation: req.Continuation,
			ExitCode:     -1,
		},
	}
	process.result.ID = process.id
	process.interactions = newInteractionBroker(process)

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

func processCapabilities(req Request, native bool) Capabilities {
	if !native {
		return Capabilities{FollowUp: true}
	}
	return Capabilities{
		Interrupt:    req.Provider == Codex || req.Provider == Pi,
		FollowUp:     req.Provider != Codex,
		Interactions: req.Interactions == InteractionRelay,
	}
}

func (r *Conversation) cancelOwner() {
	r.markStopped()
	r.runCancel()
	if err := r.client.stopProcess(context.Background(), r, true); err != nil {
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

func (c *Client) stopProcess(ctx context.Context, process *Conversation, force bool) error {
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
		process.mu.Lock()
		subprocess := process.proc
		process.mu.Unlock()
		if subprocess == nil {
			process.runCancel()
			return nil
		}
		if force {
			process.runCancel()
			killErr := subprocess.Kill()
			if process.interactions != nil {
				process.interactions.close()
			}
			return killErr
		}
		protocolErr := process.prepareStop(ctx)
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
	startedAt := time.Now()
	r.mu.Lock()
	r.proc = subprocess
	r.startedAt = startedAt
	r.result.StartedAt = startedAt
	r.mu.Unlock()
	r.appendProcessEvent(ConversationStateRunning, -1, startedAt)
	r.captureContinuation(string(r.req.Continuation))

	if r.native && r.req.Provider == Pi {
		r.piRPC = providerpi.NewRuntime(subprocess.Stdin(), providerpi.RuntimeCallbacks{
			Stream: func(event providers.StreamEvent) {
				r.appendProviderStreamEvent(event, time.Now())
			},
			Continuation: r.updatePiConversation,
			Error:        r.setProtocolError,
			Stderr: func(data string) {
				r.emit(Event{Type: EventStderr, Time: time.Now(), Data: data})
			},
			Interaction: r.providerInteractionCallback(),
		})
	}
	if r.native && r.req.Provider == Codex {
		r.configureCodex(subprocess)
	}
	if r.native && r.req.Provider == Claude {
		r.configureClaude(subprocess)
	}

	r.startHooks(r.ownerCtx, startedAt)
	r.emit(Event{Type: EventStarted, Time: startedAt, Data: fmt.Sprintf("pid=%d pgid=%d", subprocess.PID(), subprocess.PGID())})
	r.capWG.Add(2)
	if r.piRPC != nil {
		go r.capturePiRPC(subprocess.Stdout())
	} else if r.codexRPC != nil {
		go r.captureCodexRPC(subprocess.Stdout())
	} else if r.claudeRPC != nil {
		go r.captureClaudeRPC(subprocess.Stdout())
	} else {
		go r.capture(subprocess.Stdout(), EventStdout)
	}
	go r.capture(subprocess.Stderr(), EventStderr)

	if !r.wasStopped() && r.piRPC != nil && r.req.Prompt != "" {
		if err := r.piRPC.Send(r.runCtx, r.req.Prompt); err != nil {
			r.setProtocolError(fmt.Errorf("send initial pi prompt: %w", err))
		}
	}
	if !r.wasStopped() && r.codexRPC != nil {
		if err := r.codexRPC.Start(); err != nil {
			r.setProtocolError(fmt.Errorf("start codex app-server protocol: %w", err))
			r.shutdownCodex()
		}
	}
	if !r.wasStopped() && r.claudeRPC != nil {
		if err := r.claudeRPC.Start(); err != nil {
			r.setProtocolError(fmt.Errorf("start Claude stream protocol: %w", err))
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
		if err := r.client.stopProcess(context.Background(), r, true); err != nil {
			r.setProtocolError(fmt.Errorf("stop process during startup: %w", err))
		}
	}
	return nil
}

func (r *Conversation) providerInteractionCallback() func(providers.Interaction) providers.InteractionHandle {
	if r.req.Interactions != InteractionRelay {
		return nil
	}
	return r.registerProviderInteraction
}

func (r *Conversation) configureCodex(subprocess proc.Process) {
	r.codexRPC = providercodex.NewRuntime(subprocess.Stdin(), providercodex.RuntimeConfig{
		Prompt:       r.req.Prompt,
		Workdir:      r.spec.Workdir,
		Continuation: string(r.req.Continuation),
		Model:        r.req.Model,
		Sandbox:      string(r.req.Codex.Sandbox),
		Interactions: r.req.Interactions == InteractionRelay,
	}, providercodex.RuntimeCallbacks{
		Thread: func(event providercodex.Thread) {
			r.appendThread(ThreadEvent{
				ID: ThreadID(event.ID), ParentID: ThreadID(event.ParentID), Status: Status(event.Status),
			})
		},
		Text: func(event providercodex.Text) {
			r.appendStreamDeltaForThread(event.ID, event.Delta, ThreadID(event.ThreadID))
		},
		Activity:     r.appendCodexActivity,
		Continuation: r.updateCodexConversation,
		Complete:     r.completeCodex,
		Error: func(err error) {
			r.setProtocolError(err)
			r.shutdownCodex()
		},
		Interaction: r.providerInteractionCallback(),
	})
}

func (r *Conversation) configureClaude(subprocess proc.Process) {
	r.claudeRPC = providerclaude.NewRuntime(subprocess.Stdin(), providerclaude.RuntimeConfig{
		Prompt: r.req.Prompt, Interactions: r.req.Interactions == InteractionRelay,
	}, providerclaude.RuntimeCallbacks{
		Event: func(event providers.StreamEvent) {
			r.appendProviderStreamEvent(event, time.Now())
		},
		Error: func(err error) {
			r.setProtocolError(err)
		},
		Interaction: r.providerInteractionCallback(),
	})
}

func (r *Conversation) finishBeforeStart(err error) {
	r.runCancel()
	if r.interactions != nil {
		r.interactions.close()
	}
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

func activityStatusForError(err error) Status {
	if errors.Is(err, ErrStopped) {
		return StatusStopped
	}
	return StatusFailed
}

func (r *Conversation) markReady() {
	r.readyOnce.Do(func() { close(r.ready) })
}
