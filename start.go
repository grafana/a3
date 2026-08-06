package a3

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"syscall"
	"time"

	providerinternal "github.com/grafana/a3/internal/providers"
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
	preparationCtx, finishPreparation, err := c.beginPreparation(ctx)
	if err != nil {
		return nil, err
	}
	defer finishPreparation()

	req = requestSnapshot(req)
	spec, err := buildCommand(req)
	if err != nil {
		return nil, err
	}
	inspection, err := c.checkSkillPolicySupport(preparationCtx, req, spec.Workdir)
	if err != nil {
		if ctx.Err() == nil && errors.Is(err, context.Canceled) && c.isClosed() {
			return nil, ErrClientClosed
		}
		return nil, err
	}
	req, spec, cleanup, err := applyInspectedSkillPolicy(req, spec, inspection)
	if err != nil {
		return nil, err
	}
	cleanup = idempotentCleanup(cleanup)
	conversation, err := c.start(ctx, req, spec, true, cleanup)
	if err != nil && cleanup != nil {
		cleanup()
	}
	return conversation, err
}

func (c *Client) beginPreparation(ctx context.Context) (context.Context, func(), error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cleaned {
		return nil, nil, ErrClientClosed
	}

	preparationCtx, cancel := context.WithCancel(ctx)
	preparation := &clientPreparation{cancel: cancel, done: make(chan struct{})}
	c.preparing[preparation] = struct{}{}
	var once sync.Once
	finish := func() {
		once.Do(func() {
			cancel()
			c.mu.Lock()
			delete(c.preparing, preparation)
			close(preparation.done)
			c.mu.Unlock()
		})
	}
	return preparationCtx, finish, nil
}

func (c *Client) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cleaned
}

// StartCommand launches spec without rebuilding it from provider fields. It
// does not select a native provider protocol, merge command fields from req
// into spec, or inspect or apply Request.Skills. Callers that need a managed
// skill policy must use Start or Ask.
func (c *Client) StartCommand(ctx context.Context, req Request, spec CommandSpec) (*Conversation, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return c.start(ctx, requestSnapshot(req), commandSpecSnapshot(spec), false, nil)
}

func (c *Client) start(
	ctx context.Context,
	req Request,
	spec CommandSpec,
	native bool,
	cleanup func(),
) (*Conversation, error) {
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
		Capabilities:       capabilities,
		id:                 newConversationID(),
		req:                req,
		spec:               spec,
		native:             native,
		capabilities:       capabilities,
		client:             c,
		hooks:              append([]Hook(nil), c.hooks...),
		ownerCtx:           ctx,
		runCtx:             runCtx,
		runCancel:          runCancel,
		cleanup:            cleanup,
		ready:              make(chan struct{}),
		events:             make(chan Event, 64),
		done:               make(chan struct{}),
		streamNotify:       make(chan struct{}),
		streamActive:       make(map[string]ActivityEvent),
		interactionHandler: interactionHandler,
		interactions:       make(map[string]*conversationInteraction),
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

func idempotentCleanup(cleanup func()) func() {
	if cleanup == nil {
		return nil
	}
	var once sync.Once
	return func() { once.Do(cleanup) }
}

func (r *Conversation) runCleanup() {
	if r.cleanup != nil {
		r.cleanup()
	}
}

func processCapabilities(provider Provider, native bool) Capabilities {
	if !native {
		return Capabilities{FollowUp: true}
	}
	return Capabilities{
		Interrupt:    provider == Codex || provider == Pi,
		FollowUp:     provider != Codex,
		Interactions: provider == Claude || provider == Codex || provider == Pi || provider == TestEcho,
	}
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
		process.runCleanup()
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
	if r.piRPC != nil {
		go r.capturePiRPC(subprocess.Stdout())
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

	if !r.wasStopped() && r.piRPC != nil && r.req.verifySkillRegistry {
		commands, err := r.piRPC.GetCommands(r.runCtx)
		if err != nil {
			return r.failAfterProcessStart(r.piRegistryRequestError(err))
		}
		expected := make([]providerinternal.Skill, 0, len(r.req.skillExpected))
		for _, skill := range r.req.skillExpected {
			expected = append(expected, providerinternal.Skill{Name: skill.Name, Location: skill.Location})
		}
		if err := providerpi.VerifySkillRegistry(commands, expected); err != nil {
			err := unsupportedSkillPolicyError(
				r.req.Provider,
				r.req.Skills.Mode,
				fmt.Sprintf("live registry verification failed: %v", err),
			)
			return r.failAfterProcessStart(err)
		}
	}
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
			r.setProtocolError(fmt.Errorf("start claude stream-json protocol: %w", err))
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

func (r *Conversation) piRegistryRequestError(err error) error {
	if !r.wasStopped() {
		return fmt.Errorf("verify Pi live skill registry: %w", err)
	}
	if ownerErr := r.ownerCtx.Err(); ownerErr != nil {
		return errors.Join(ErrStopped, ownerErr)
	}
	return errors.Join(ErrStopped, err)
}

func (r *Conversation) failAfterProcessStart(err error) error {
	r.setProtocolError(err)
	r.finishInputStartup()
	r.client.mu.Lock()
	if r.phase == processStarting {
		r.phase = processRunning
	}
	r.client.mu.Unlock()
	if killErr := r.proc.Kill(); killErr != nil {
		r.setCaptureError(fmt.Errorf("kill provider after startup failure: %w", killErr))
	}
	r.wait()
	return err
}

func (r *Conversation) configureCodex(subprocess proc.Process) {
	r.codexRPC = providercodex.NewRuntime(subprocess.Stdin(), providercodex.RuntimeConfig{
		Prompt:       r.req.Prompt,
		Workdir:      r.spec.Workdir,
		Continuation: string(r.req.Continuation),
		Model:        r.req.Model,
		Sandbox:      string(r.req.Codex.Sandbox),
		ExtraRoots:   append([]string(nil), r.req.Skills.ExtraRoots...),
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
			r.shutdownCodex()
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
	return req.ExtraArgs[0] == "interaction" || req.ExtraArgs[0] == "interaction-secret"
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
