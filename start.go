package a3

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"syscall"
	"time"

	"github.com/grafana/a3/internal/providers"
	provideracp "github.com/grafana/a3/internal/providers/acp"
	providerclaude "github.com/grafana/a3/internal/providers/claude"
	providercodex "github.com/grafana/a3/internal/providers/codex"
	providerpi "github.com/grafana/a3/internal/providers/pi"
	providertestecho "github.com/grafana/a3/internal/providers/testecho"
	"github.com/grafana/a3/pkg/codex"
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
	if req.EventHistoryLimit < 0 {
		return nil, errors.New("a3: event history limit must not be negative")
	}
	req = requestSnapshot(req)
	if err := validateGoals(req, true); err != nil {
		return nil, err
	}
	req = prepareGoalRequest(req)
	if err := validatePermissionAutoreply(req, true); err != nil {
		return nil, err
	}
	if err := validateMCPServers(req, true); err != nil {
		return nil, err
	}
	if err := validateACPSessionOptions(req, true); err != nil {
		return nil, err
	}
	if err := validateImages(req, true); err != nil {
		return nil, err
	}
	if err := validateAttachments(req, true); err != nil {
		return nil, err
	}
	spec, err := buildCommand(req)
	if err != nil {
		return nil, err
	}

	if err := attachOpenCodeServer(&req, &spec); err != nil {
		return nil, err
	}
	images, err := inlineImages(req)
	if err != nil {
		return nil, err
	}
	return c.start(ctx, req, spec, true, images)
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
	if req.EventHistoryLimit < 0 {
		return nil, errors.New("a3: event history limit must not be negative")
	}
	req = requestSnapshot(req)
	if err := validateGoals(req, false); err != nil {
		return nil, err
	}
	if err := validatePermissionAutoreply(req, false); err != nil {
		return nil, err
	}
	if err := validateMCPServers(req, false); err != nil {
		return nil, err
	}
	if err := validateACPSessionOptions(req, false); err != nil {
		return nil, err
	}
	if err := validateImages(req, false); err != nil {
		return nil, err
	}
	if err := validateAttachments(req, false); err != nil {
		return nil, err
	}
	return c.start(ctx, req, commandSpecSnapshot(spec), false, nil)
}

// images are req.Images read for a provider that takes them inline.
func (c *Client) start(ctx context.Context, req Request, spec CommandSpec, native bool, images []providers.Image) (*Conversation, error) {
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
		images:              images,
		claudeTasks:         claudeTaskList(req),
		claudeGoals:         claudeGoalTracker(req),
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
	// mark the CLI and everything it starts, so Stop and Close can end processes that left
	// its process group.
	process.runCtx = context.WithValue(process.runCtx, processOwnerContextKey{}, process.processOwner())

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
		Interrupt:              provider == Codex || provider == Pi || provider == CursorSDK || usesACP(provider),
		FollowUp:               provider != Codex && provider != CursorSDK,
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
	r.rememberChildren()
	r.markStopped()
	r.cancelInteractions()
	// Stop the provider before canceling runCtx so graceful stop exchanges
	// (such as Pi's clear_queue + abort) finish while the process can answer.
	if err := r.client.stopProcess(context.Background(), r, true); err != nil {
		r.setProtocolError(fmt.Errorf("cancel process owner: %w", err))
	}
	r.runCancel()
}

// rememberChildren lists the CLI's descendants for the end of a stopped
// conversation, before the CLI can end: they move to init after it. Each
// way to stop a conversation calls it first. Failed inspection is recorded
// for Stop and Wait; owner-based cleanup is still attempted.
func (r *Conversation) rememberChildren() {
	r.mu.Lock()
	subprocess := r.proc
	known := r.stopChildren != nil
	r.mu.Unlock()
	if subprocess == nil || known {
		return
	}
	children, err := proc.Descendants(subprocess.PID())
	if err != nil {
		r.setCaptureError(fmt.Errorf("inspect descendants before stopping: %w", err))
	}
	if children == nil {
		children = []proc.ProcessRef{}
	}
	r.mu.Lock()
	r.stopChildren = children
	r.mu.Unlock()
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
	if ctx == nil {
		ctx = context.Background()
	}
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
		process.rememberChildren()
		process.mu.Lock()
		subprocess := process.proc
		process.mu.Unlock()
		if stopper, ok := subprocess.(interface{ MarkStopped() }); ok {
			stopper.MarkStopped()
		}
		protocolHandled, protocolErr := process.prepareStop()
		if subprocess == nil {
			process.runCancel()
			return protocolErr
		}
		if force {
			return errors.Join(protocolErr, subprocess.Kill())
		}
		// On Windows, Signal terminates the job immediately because Windows has
		// no catchable SIGTERM. Give protocol-based providers a short grace
		// window to flush final turn output and exit cleanly after prepareStop;
		// MarkStopped ensures Wait still terminates any surviving job tree.
		if runtime.GOOS == "windows" && protocolHandled && protocolErr == nil {
			timer := time.NewTimer(2 * time.Second)
			defer timer.Stop()
			select {
			case <-process.done:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			case <-timer.C:
			}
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
			SessionEntries: r.appendSessionTree,
			Interaction: func(event providerpi.Interaction) {
				r.handleProviderInteraction(piProviderInteraction(event))
			},
			Continuation: r.updatePiConversation,
			ContextUsage: r.appendContextUsage,
			Error:        r.setProtocolError,
			Stderr: func(data string) {
				r.emit(Event{Type: EventStderr, Time: time.Now(), Data: data})
			},

			Notice:          func(text string) { r.appendStreamDeltaForThread("pi-notice", text, "") },
			Compaction:      r.appendPiCompaction,
			SystemNotice:    r.appendPiNotice,
			ExtensionStatus: r.appendPiExtensionStatus,
			ExtensionWidget: r.appendPiExtensionWidget,
			EditorText:      r.appendPiEditorText,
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
	if r.native && r.req.Provider == CursorSDK {
		r.configureCursorSDK(subprocess)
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
	r.providerExited = make(chan struct{})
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
	} else if r.cursorSDK != nil {
		go r.captureRPC(subprocess.Stdout(), r.cursorSDK.HandleLine)
	} else {
		go r.capture(subprocess.Stdout(), EventStdout)
	}
	go r.capture(subprocess.Stderr(), EventStderr)

	// the turn can compact, fork the session first, send images, and read the session's
	// entries around its prompt.
	if !r.wasStopped() && r.piRPC != nil && (r.req.Pi.Compact || r.req.Prompt != "") {
		if err := r.piRPC.Start(providerpi.TurnStart{
			Prompt:              r.req.Prompt,
			Images:              r.images,
			Compact:             r.req.Pi.Compact,
			CompactInstructions: r.req.Pi.CompactInstructions,
			ForkBefore:          r.req.Pi.ForkBefore,
			NavigateTo:          r.req.Pi.NavigateTo,
			NavigateCommand:     r.req.Pi.NavigateCommand,
			SetModel:            r.req.Pi.SetModel,
			ThinkingLevel:       r.req.Pi.ThinkingLevel,
			ReadEntries:         r.req.Pi.ReadTurnEntries,
		}); err != nil {
			r.setProtocolError(fmt.Errorf("start the pi turn: %w", err))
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
	if !r.wasStopped() && r.cursorSDK != nil {
		if err := r.cursorSDK.Start(); err != nil {
			r.setProtocolError(fmt.Errorf("start the Cursor SDK worker: %w", err))
			r.shutdownProvider()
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
		if err := r.client.stopProcess(context.Background(), r, true); err != nil {
			r.setProtocolError(fmt.Errorf("stop process during startup: %w", err))
		}
	}
	return nil
}

func (r *Conversation) configureCodex(subprocess proc.Process) {
	r.codexRPC = providercodex.NewRuntime(subprocess.Stdin(), providercodex.RuntimeConfig{
		Goal:           nativeGoalAction(r.req.Goal),
		ForkOnBusy:     r.req.Codex.ForkOnBusy,
		GroupQuestions: r.req.GroupQuestions,
		Prompt:         r.req.Prompt,
		Workdir:        r.spec.Workdir,
		Continuation:   string(r.req.Continuation),
		Model:          r.req.Model,
		Sandbox:        string(r.req.Codex.Sandbox),
		Ephemeral:      r.req.Codex.Ephemeral,

		Config:                codexConfig(r.req.Codex),
		DeveloperInstructions: r.req.Codex.DeveloperInstructions,
		ApprovalPolicy:        string(r.req.Codex.ApprovalPolicy),
		ApprovalsReviewer:     string(r.req.Codex.ApprovalsReviewer),
		Compact:               r.req.Codex.Compact,
		CollaborationMode:     r.req.Codex.CollaborationMode,
		RevertBeforeTurn:      r.req.Codex.RevertBeforeTurn,
		ImagePaths:            imagePaths(r.req.Images),
		Skills:                codexSkills(codexOverrides(r.req.Codex).Skills),
	}, providercodex.RuntimeCallbacks{
		Thread: func(event providercodex.Thread) {
			r.appendThreadWithOrigin(ThreadEvent{
				ID: ThreadID(event.ID), ParentID: ThreadID(event.ParentID), Status: Status(event.Status), Title: event.Title,
			}, false)
		},
		Text: func(event providercodex.Text) {
			r.appendStreamDeltaForThread(event.ID, event.Delta, ThreadID(event.ThreadID))
		},
		Reasoning: func(event providercodex.Text) {
			r.appendReasoning(event.ID, event.Delta, ThreadID(event.ThreadID))
		},
		TextEnd: func(event providercodex.Text) {
			r.appendTextEnd(event.ID, ThreadID(event.ThreadID))
		},
		ContextUsage: r.appendContextUsage,
		Goal:         r.appendGoal,
		Activity:     r.appendCodexActivity,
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
		GoalObjective: antigravityGoalObjective(r.req),
		Agent:         string(r.req.Provider),
		Prompt:        r.req.Prompt,
		Workdir:       r.spec.Workdir,
		Session:       string(r.req.Continuation),
		Model:         r.req.Model,
		MCPServers:    acpMCPServers(r.req.MCPServers),

		UnadvertisedHTTPMCP: r.req.Provider == Antigravity,
		Mode:                r.req.SessionMode,
		ThoughtLevel:        r.req.ThoughtLevel,
		// OpenCode and Antigravity models differ in which thought levels they offer.
		ThoughtLevelIfOffered: r.req.Provider == Opencode || r.req.Provider == Antigravity,
		RewindSession:         openCodeRewindSession(r.req.openCodeServer),
		SystemPromptAppend:    r.req.SystemPromptAppend,
		PreapprovedTitles:     preapprovedPermissionTitles(r.req.Provider, r.req.MCPServers),
		PreapprovedMCPTools:   preapprovedMCPTools(r.req.Provider, r.req.MCPServers),
		PreferResume:          r.req.Provider == Antigravity,
		Describe:              r.req.describe,
		AuthMethod:            acpAuthMethod(r.req),
		SignIn:                r.req.signInMethod != "",
		SignOut:               r.req.signOut,
		Images:                r.images,
		Attachments:           providerAttachments(r.req.Attachments),

		AdditionalDirectories:   r.req.AdditionalDirectories,
		PendingQuestionTool:     acpPendingQuestionTool(r.req.Provider),
		HoldAfterPrompt:         acpHoldAfterPrompt(r),
		PromptInactivityTimeout: acpPromptInactivityTimeout(r.req.Provider),
	}, provideracp.Callbacks{
		TextEnd:        func() { r.appendTextEnd("", "") },
		BackgroundOnly: r.noteBackgroundOnly,
		Text: func(event provideracp.Text) {
			r.appendStreamDelta(event.ID, event.Delta)
		},
		Reasoning: func(event provideracp.Text) {
			r.appendReasoning(event.ID, event.Delta, "")
		},
		ContextUsage:   r.appendContextUsage,
		Goal:           r.appendGoal,
		SessionOptions: r.appendSessionOptions,
		Activity:       r.appendACPActivity,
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

		Images:                 r.images,
		PlanExitPermissionMode: r.req.Claude.PlanExitPermissionMode,
		SkillCommand:           r.req.Claude.SkillCommand,
	}, providerclaude.RuntimeCallbacks{
		Interaction: func(event providerclaude.Interaction) {
			r.handleProviderInteraction(claudeProviderInteraction(event))
		},
		Error:          r.setProtocolError,
		ContextUsage:   r.appendContextUsage,
		BackgroundOnly: r.noteBackgroundOnly,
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

// codexSkills are the skill items of a Codex turn.
func codexSkills(skills []codex.Skill) []providercodex.Skill {
	items := make([]providercodex.Skill, 0, len(skills))
	for _, skill := range skills {
		items = append(items, providercodex.Skill{Name: skill.Name, Path: skill.Path})
	}
	return items
}

func codexOverrides(options codex.Options) codex.Overrides {
	if options.Overrides != nil {
		return *options.Overrides
	}
	return codex.Overrides{}
}

func codexConfig(options codex.Options) map[string]any {
	raw := codexOverrides(options).Config
	if raw == nil {
		return nil
	}
	out := make(map[string]any, len(raw))
	for key, value := range raw {
		out[key] = value
	}
	return out
}
