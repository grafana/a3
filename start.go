package a3

import (
	"context"
	"errors"
	"fmt"
	"syscall"
	"time"

	provideracp "github.com/grafana/a3/internal/providers/acp"
	providerclaude "github.com/grafana/a3/internal/providers/claude"
	providercodex "github.com/grafana/a3/internal/providers/codex"
	providerpi "github.com/grafana/a3/internal/providers/pi"
	providertestecho "github.com/grafana/a3/internal/providers/testecho"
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
	if err := validatePermissionAutoreply(req, true); err != nil {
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
	req = requestSnapshot(req)
	if err := validatePermissionAutoreply(req, false); err != nil {
		return nil, err
	}
	return c.start(ctx, req, commandSpecSnapshot(spec), false)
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
	capabilities := processCapabilities(req.Provider, native)
	interactionHandler := req.InteractionHandler
	if interactionHandler == nil {
		interactionHandler = c.interactionHandler
	}
	process := &Conversation{
		Capabilities:        capabilities,
		id:                  newConversationID(),
		req:                 req,
		spec:                spec,
		native:              native,
		capabilities:        capabilities,
		client:              c,
		hooks:               append([]Hook(nil), c.hooks...),
		ownerCtx:            ctx,
		runCtx:              runCtx,
		runCancel:           runCancel,
		ready:               make(chan struct{}),
		events:              make(chan Event, 64),
		done:                make(chan struct{}),
		streamNotify:        make(chan struct{}),
		streamActive:        make(map[string]ActivityEvent),
		interactionHandler:  interactionHandler,
		permissionAutoreply: req.PermissionAutoreply,
		interactions:        make(map[string]*conversationInteraction),
		result: Result{
			ID:           "",
			Provider:     req.Provider,
			Continuation: req.Continuation,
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

func processCapabilities(provider Provider, native bool) Capabilities {
	if !native {
		return Capabilities{FollowUp: true}
	}
	if provider == GrafanaAssistant {
		return Capabilities{}
	}
	return Capabilities{
		Interrupt:              provider == Codex || provider == Pi || usesACP(provider),
		FollowUp:               provider != Codex,
		Interactions:           provider == Claude || provider == Codex || provider == Pi || provider == TestEcho || usesACP(provider),
		PermissionInteractions: provider == Claude || provider == Codex || provider == TestEcho || usesACP(provider),
	}
}

func validatePermissionAutoreply(req Request, native bool) error {
	switch req.PermissionAutoreply {
	case "", PermissionAutoreplyOff:
		return nil
	case PermissionAutoreplyDeny, PermissionAutoreplyApprove:
	default:
		return fmt.Errorf("invalid permission autoreply %q: want off, deny, or approve", req.PermissionAutoreply)
	}
	if !processCapabilities(req.Provider, native).PermissionInteractions {
		return &PermissionAutoreplyUnsupportedError{Provider: req.Provider}
	}
	return nil
}

func (r *Conversation) cancelOwner() {
	r.markStopped()
	r.cancelInteractions()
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
			Interaction: func(event providerpi.Interaction) {
				r.handleProviderInteraction(piProviderInteraction(event))
			},
			Continuation: r.updatePiConversation,
			Error:        r.setProtocolError,
			Stderr: func(data string) {
				r.emit(Event{Type: EventStderr, Time: time.Now(), Data: data})
			},
		})
	}
	if r.native && r.req.Provider == Codex {
		r.configureCodex(subprocess)
	}
	if r.native && r.req.Provider == Claude {
		r.configureClaude(subprocess)
	}
	if r.native && usesACP(r.req.Provider) {
		r.configureACP(subprocess)
	}
	if r.native && r.req.Provider == TestEcho && usesTestEchoInteractionRuntime(r.req) {
		r.testEchoRPC = providertestecho.NewRuntime(subprocess.Stdin(), providertestecho.RuntimeCallbacks{
			Interaction: func(event providertestecho.Interaction) {
				r.handleProviderInteraction(testEchoProviderInteraction(event))
			},
		})
	}

	r.startHooks(r.ownerCtx, startedAt)
	r.emit(Event{Type: EventStarted, Time: startedAt, Data: fmt.Sprintf("pid=%d pgid=%d", subprocess.PID(), subprocess.PGID())})
	r.capWG.Add(2)
	if r.acpRPC != nil {
		go r.captureRPC(subprocess.Stdout(), r.acpRPC.HandleLine)
	} else if r.piRPC != nil {
		go r.captureRPC(subprocess.Stdout(), r.piRPC.HandleLine)
	} else if r.codexRPC != nil {
		go r.captureRPC(subprocess.Stdout(), r.codexRPC.HandleLine)
	} else if r.claudeRPC != nil {
		go r.captureRPC(subprocess.Stdout(), r.claudeRPC.HandleLine)
	} else if r.testEchoRPC != nil {
		go r.captureRPC(subprocess.Stdout(), r.testEchoRPC.HandleLine)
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
			r.shutdownProvider()
		}
	}
	if !r.wasStopped() && r.claudeRPC != nil {
		if err := r.claudeRPC.Start(); err != nil {
			r.setProtocolError(fmt.Errorf("start claude stream-json protocol: %w", err))
		}
	}
	if !r.wasStopped() && r.acpRPC != nil {
		if err := r.acpRPC.Start(); err != nil {
			r.setProtocolError(fmt.Errorf("start %s ACP protocol: %w", r.req.Provider, err))
			r.shutdownProvider()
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
	r.codexRPC = providercodex.NewRuntime(subprocess.Stdin(), providercodex.RuntimeConfig{
		Prompt:       r.req.Prompt,
		Workdir:      r.spec.Workdir,
		Continuation: string(r.req.Continuation),
		Model:        r.req.Model,
		Sandbox:      string(r.req.Codex.Sandbox),
	}, providercodex.RuntimeCallbacks{
		Thread: func(event providercodex.Thread) {
			r.appendThread(ThreadEvent{
				ID: ThreadID(event.ID), ParentID: ThreadID(event.ParentID), Status: Status(event.Status),
			})
		},
		Text: func(event providercodex.Text) {
			r.appendStreamDeltaForThread(event.ID, event.Delta, ThreadID(event.ThreadID))
		},
		Activity: r.appendCodexActivity,
		Interaction: func(event providercodex.Interaction) {
			r.handleProviderInteraction(codexProviderInteraction(event))
		},
		Continuation: r.updateCodexConversation,
		Complete:     r.completeCodex,
		Error: func(err error) {
			r.setProtocolError(err)
			r.shutdownProvider()
		},
	})
}

// configureACP drives providers whose CLI exposes an Agent Client Protocol agent.
// ACP agents outlive one turn, so a3 owns their prompts, session, and shutdown.
func (r *Conversation) configureACP(subprocess proc.Process) {
	r.acpRPC = provideracp.NewRuntime(subprocess.Stdin(), provideracp.Config{
		Agent:   string(r.req.Provider),
		Prompt:  r.req.Prompt,
		Workdir: r.spec.Workdir,
		Session: string(r.req.Continuation),
		Model:   r.req.Model,
	}, provideracp.Callbacks{
		Text: func(event provideracp.Text) {
			r.appendStreamDelta(event.ID, event.Delta)
		},
		Activity: r.appendACPActivity,
		Interaction: func(event provideracp.Interaction) {
			r.handleProviderInteraction(acpProviderInteraction(event))
		},
		Continuation: r.updateACPSession,
		Complete:     r.completeACP,
		Error: func(err error) {
			r.setProtocolError(err)
			r.shutdownProvider()
		},
	})
}

func (r *Conversation) configureClaude(subprocess proc.Process) {
	r.claudeRPC = providerclaude.NewRuntime(subprocess.Stdin(), providerclaude.RuntimeConfig{
		Prompt: r.req.Prompt,
	}, providerclaude.RuntimeCallbacks{
		Interaction: func(event providerclaude.Interaction) {
			r.handleProviderInteraction(claudeProviderInteraction(event))
		},
		Error: r.setProtocolError,
	})
}

func usesTestEchoInteractionRuntime(req Request) bool {
	if len(req.ExtraArgs) == 0 {
		return false
	}
	return req.ExtraArgs[0] == "interaction" || req.ExtraArgs[0] == "interaction-secret" || req.ExtraArgs[0] == "interaction-permission"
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

func activityStatusForError(err error) Status {
	if errors.Is(err, ErrStopped) {
		return StatusStopped
	}
	return StatusFailed
}

func (r *Conversation) markReady() {
	r.readyOnce.Do(func() { close(r.ready) })
}
