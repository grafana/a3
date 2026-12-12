package a3

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/grafana/a3/internal/providers"
	provideracp "github.com/grafana/a3/internal/providers/acp"
	providerclaude "github.com/grafana/a3/internal/providers/claude"
	providercodex "github.com/grafana/a3/internal/providers/codex"
	providercursorsdk "github.com/grafana/a3/internal/providers/cursorsdk"
	providerpi "github.com/grafana/a3/internal/providers/pi"
	providertestecho "github.com/grafana/a3/internal/providers/testecho"
	"github.com/grafana/a3/pkg/codex"
	"github.com/grafana/a3/pkg/cursorsdk"
	"github.com/grafana/a3/pkg/proc"
)

// Conversation is one live agent conversation.
//
// Callers can consume provider-neutral Stream events, answer provider prompts
// with InteractionReply, write input to interactive providers, Stop the
// conversation, or Wait for the final Result. Passive lifecycle callbacks are
// delivered through Hook. Conversation methods are safe to call from multiple
// goroutines unless a provider-specific transport documents otherwise.
type Conversation struct {
	// Capabilities is the conversation capability snapshot. Callers should treat it as
	// read-only and use operation errors as authoritative.
	Capabilities Capabilities `json:"-"`

	id           string
	req          Request
	spec         CommandSpec
	native       bool
	capabilities Capabilities
	proc         proc.Process
	// stopChildren are the CLI's descendants when a stop began.
	stopChildren []proc.ProcessRef
	// onBackgroundOnly hears that the provider ended its reply and runs on only for
	// background work; see OnBackgroundOnly.
	backgroundOnlyMu sync.Mutex
	onBackgroundOnly func()
	client           *Client
	hooks            []Hook
	ownerCtx         context.Context
	startedAt        time.Time
	runCtx           context.Context
	runCancel        context.CancelFunc
	ready            chan struct{}
	readyOnce        sync.Once
	phase            processPhase

	// claudeTasks adds Claude Code's task list to its records.
	claudeTasks *providerclaude.TaskList
	claudeGoals *providerclaude.GoalTracker
	// images are Request.Images, read for a provider that takes them inline.
	images []providers.Image
	// followSubagents starts the follow of Request.FollowSubagents once.

	followSubagents sync.Once
	// antigravityFollow is the run's follow of Antigravity's children, once it starts.
	antigravityFollow atomic.Pointer[antigravityFollow]

	events    chan Event
	done      chan struct{}
	capWG     sync.WaitGroup
	acpRPC    *provideracp.Runtime
	claudeRPC *providerclaude.Runtime
	piRPC     *providerpi.Runtime
	codexRPC  *providercodex.Runtime
	// cursorSDK drives the Cursor SDK worker.
	cursorSDK      *providercursorsdk.Runtime
	testEchoRPC    *providertestecho.Runtime
	eventsClosed   bool
	inputMu        sync.Mutex
	inputRequested bool
	inputClosed    bool
	inputDone      bool

	deliveryMu           sync.Mutex
	deliveryBlockID      string
	deliveryQueue        []streamDeliveryOperation
	interactionHandler   InteractionHandler
	permissionAutoreply  PermissionAutoreply
	interactionMu        sync.Mutex
	interactions         map[string]*conversationInteraction
	streamRequested      bool
	waitOwnsInteractions bool
	interactionsClosed   bool

	streamMu     sync.Mutex
	streamEvents []StreamEvent
	// streamEventBase is the logical index of streamEvents[0] after single-consumer
	// prefix compaction. streamReaders counts active Stream/StreamDeltas readers so
	// prefix compaction only runs when a single reader is active.

	streamEventBase    int
	streamReaders      int
	streamNotify       chan struct{}
	streamClosed       bool
	streamText         []byte
	streamRuneCount    int
	streamTextID       string
	streamTextThreadID ThreadID
	streamSegmentStart int
	streamSegmentDone  bool
	streamActive       map[string]ActivityEvent
	streamThreads      map[ThreadID]ThreadEvent
	// streamThreadText is each child thread's text so far.
	//

	streamThreadText map[ThreadID][]byte

	mu               sync.Mutex
	result           Result
	continuationSent bool
	waitErr          error
	protocolErr      error
	captureErr       error
	captureDetached  atomic.Bool
	captureMu        sync.RWMutex
	finished         bool
	stopped          bool
	expectedShutdown bool
	hookMu           sync.Mutex
	hookCtxs         []context.Context
	stdoutHookMu     sync.Mutex
	stdout           bytes.Buffer
	stderr           boundedTailBuffer
}

// maxCapturedStderrBytes caps retained stderr per conversation so noisy
// subprocess logging cannot grow memory unboundedly while preserving the
// trailing error context.
const maxCapturedStderrBytes = 256 << 10

type boundedTailBuffer struct {
	buf       []byte
	truncated bool
}

func (b *boundedTailBuffer) writeLine(line string) {
	need := len(line) + 1
	if need >= maxCapturedStderrBytes {
		b.truncated = b.truncated || len(b.buf) > 0 || need > maxCapturedStderrBytes
		// Keep the trailing maxCapturedStderrBytes bytes of the single huge line.
		tailLen := maxCapturedStderrBytes - 1
		b.buf = append(b.buf[:0], line[len(line)-tailLen:]...)
		b.buf = append(b.buf, '\n')
		return
	}
	if len(b.buf)+need > maxCapturedStderrBytes {
		b.truncated = true
		drop := len(b.buf) + need - maxCapturedStderrBytes
		copy(b.buf, b.buf[drop:])
		b.buf = b.buf[:len(b.buf)-drop]
	}
	b.buf = append(b.buf, line...)
	b.buf = append(b.buf, '\n')
}

func (b *boundedTailBuffer) String() string {
	return string(b.buf)
}

func (b *boundedTailBuffer) takeString() string {
	if len(b.buf) == 0 {
		return ""
	}
	out := string(b.buf)
	b.buf = nil
	return out
}

func requestSnapshot(req Request) Request {
	if req.Provider == CursorSDK && req.CursorSDK.SDKDir == "" {
		req.CursorSDK.SDKDir = os.Getenv("A3_CURSOR_SDK_DIR")
	}
	req.InitialGoal = cloneGoal(req.InitialGoal)
	if req.Goal != nil {
		action := *req.Goal
		req.Goal = &action
	}
	req.ExtraArgs = append([]string(nil), req.ExtraArgs...)
	req.Env = append([]string(nil), req.Env...)
	req.Tags = cloneStringMap(req.Tags)
	req.MCPServers = cloneMCPServers(req.MCPServers)
	req.Images = append([]Image(nil), req.Images...)
	req.AdditionalDirectories = append([]string(nil), req.AdditionalDirectories...)
	req.Attachments = append([]Attachment(nil), req.Attachments...)
	if req.Codex.Overrides != nil {
		overrides := *req.Codex.Overrides
		overrides.Config = cloneJSONMap(overrides.Config)
		overrides.Skills = append([]codex.Skill(nil), overrides.Skills...)
		req.Codex.Overrides = &overrides
	}
	req.CursorSDK.SettingSources = append([]cursorsdk.SettingSource(nil), req.CursorSDK.SettingSources...)
	return req
}

func cloneStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}

func cloneMCPServers(in []MCPServer) []MCPServer {
	if len(in) == 0 {
		return nil
	}
	out := make([]MCPServer, len(in))
	for i, server := range in {
		server.Headers = cloneStringMap(server.Headers)
		server.Env = cloneStringMap(server.Env)
		server.Args = append([]string(nil), server.Args...)
		server.PreapprovedTools = append([]string(nil), server.PreapprovedTools...)
		out[i] = server
	}
	return out
}

// cloneJSONMap owns every encoded native option across asynchronous startup.
func cloneJSONMap(in map[string]json.RawMessage) map[string]json.RawMessage {
	if in == nil {
		return nil
	}
	out := make(map[string]json.RawMessage, len(in))
	for key, value := range in {
		out[key] = append(json.RawMessage(nil), value...)
	}
	return out
}

func commandSpecSnapshot(spec CommandSpec) CommandSpec {
	spec.Args = append([]string(nil), spec.Args...)
	spec.Env = append([]string(nil), spec.Env...)
	return spec
}

// ID returns the durable conversation identifier.
//
// Conversation IDs look like a3-conversation-YYYYMMDDTHHMMSS-xxxxxxxxxxxx, where the
// timestamp is UTC and the suffix is 12 lowercase hex characters.
func (r *Conversation) ID() string {
	return r.id
}

func (r *Conversation) pid() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.proc == nil {
		return 0
	}
	return r.proc.PID()
}

// processOwner is the proc.OwnerEnv value of the conversation's processes.
func (r *Conversation) processOwner() string {
	return r.client.owner + "/" + r.id
}

func (r *Conversation) pgid() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.proc == nil {
		return 0
	}
	return r.proc.PGID()
}

func (r *Conversation) eventStream() <-chan Event {
	return r.events
}

// Input returns a writer for provider input.
//
// Write sends input and leaves input open for later writes. Close marks input
// complete without stopping the process. Once Input is called, the caller owns
// closing it after the final message. If Input is never called, Wait closes
// provider input automatically. Call Input before Wait: if Wait establishes
// automatic input closure first, later writes fail because input is closed.
// For stdin-based providers, each write is normalized to end with a newline.
// Pi uses its JSONL RPC transport and sends each write as a steering prompt.
// Providers whose Capabilities.FollowUp is false reject writes with
// ErrFollowUpUnsupported. Close remains available so callers can finish input
// uniformly after inspecting capabilities.
func (r *Conversation) Input() io.WriteCloser {
	r.inputMu.Lock()
	r.inputRequested = true
	r.inputMu.Unlock()
	return processInput{process: r}
}

// InterruptAgent asks a supported provider transport to interrupt its active
// agent turn. It does not directly stop the provider process or wait for it to
// exit; the provider decides how an interrupted turn settles. Managed Codex
// exits after settling an interrupted turn, while Pi remains available for
// later input.
//
// Codex and Pi processes created by Start currently support interruption.
// Exact commands and other providers return ErrInterruptUnsupported.
func (r *Conversation) InterruptAgent(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	r.mu.Lock()
	finished := r.finished
	r.mu.Unlock()
	if finished {
		return nil
	}
	if !r.capabilities.Interrupt {
		return ErrInterruptUnsupported
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	select {
	case <-r.ready:
	case <-r.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}

	r.mu.Lock()
	finished = r.finished
	r.mu.Unlock()
	if finished {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.acpRPC != nil {
		if err := r.acpRPC.Interrupt(ctx); err != nil {
			return fmt.Errorf("interrupt %s agent: %w", r.req.Provider, err)
		}
		return nil
	}
	if r.codexRPC != nil {
		if err := r.codexRPC.Interrupt(); err != nil {
			return fmt.Errorf("interrupt Codex agent: %w", err)
		}
		return nil
	}
	if r.piRPC != nil {
		if err := r.piRPC.Abort(ctx); err != nil {
			return fmt.Errorf("interrupt Pi agent: %w", err)
		}
		return nil
	}
	if r.cursorSDK != nil {
		if err := r.cursorSDK.Interrupt(); err != nil {
			return fmt.Errorf("interrupt the Cursor run: %w", err)
		}
		return nil
	}
	return ErrInterruptUnavailable
}

type processInput struct {
	process *Conversation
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

func (r *Conversation) writeInput(ctx context.Context, text string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if !r.capabilities.FollowUp {
		return ErrFollowUpUnsupported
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
	if r.acpRPC != nil {
		return r.acpRPC.Send(ctx, text)
	}
	if r.codexRPC != nil {
		return errors.New("process input is managed by the Codex runtime")
	}
	if r.cursorSDK != nil {
		return errors.New("process input is managed by the Cursor SDK runtime")
	}
	if r.claudeRPC != nil {
		return r.claudeRPC.Send(ctx, text)
	}
	if r.testEchoRPC != nil {
		return errors.New("process input is managed by the TestEcho interaction runtime")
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

func (r *Conversation) closeInput() error {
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

func (r *Conversation) closeUnrequestedInput() error {
	select {
	case <-r.done:
		return nil
	default:
	}
	r.inputMu.Lock()
	defer r.inputMu.Unlock()
	if r.inputRequested || r.inputClosed {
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

func (r *Conversation) finishInputStartup() {
	r.inputMu.Lock()
	defer r.inputMu.Unlock()
	if r.inputClosed {
		if err := r.closeAttachedInputLocked(); err != nil {
			r.setProtocolError(fmt.Errorf("close provider input: %w", err))
		}
	}
	r.markReady()
}

func (r *Conversation) closeAttachedInputLocked() error {
	if r.inputDone {
		return nil
	}
	if r.acpRPC != nil {
		// The ACP runtime keeps writing JSON-RPC traffic until the final turn
		// settles, so it owns the real stdin close.
		if err := r.acpRPC.FinishInput(); err != nil {
			return err
		}
		r.inputDone = true
		return nil
	}
	if r.codexRPC != nil || r.cursorSDK != nil {
		// The app-server runtime and the Cursor SDK worker take requests
		// throughout the turn. Public input close is therefore logical.
		r.inputDone = true
		return nil
	}
	if r.claudeRPC != nil {
		if err := r.claudeRPC.FinishInput(); err != nil {
			return err
		}
		r.inputDone = true
		return nil
	}
	if r.testEchoRPC != nil {
		if err := r.testEchoRPC.FinishInput(); err != nil {
			return err
		}
		r.inputDone = true
		return nil
	}
	if r.piRPC != nil {
		if err := r.piRPC.FinishInput(); err != nil {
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

func (r *Conversation) inputUnavailableError() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.waitErr != nil {
		return r.waitErr
	}
	return errors.New("process is finished")
}

// Wait blocks until the process finishes or ctx is canceled.
//
// Canceling ctx stops waiting only; it does not stop the provider process. If
// Input was never called, Wait closes provider input before it waits. Otherwise
// the caller owns closing input. When no interaction handler or public Stream
// owns provider prompts, Wait cancels them before waiting. The returned result
// includes captured output and the assembled assistant message when the process
// completes.
func (r *Conversation) Wait(ctx context.Context) (Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	r.prepareInteractionWait()
	if err := r.closeUnrequestedInput(); err != nil && !errors.Is(err, os.ErrClosed) {
		// A transport can fail while Wait is closing automatic input. Preserve
		// that error, but still wait for the process lifecycle to finish so the
		// caller receives its final captured result.
		r.setProtocolError(fmt.Errorf("close provider input before waiting: %w", err))
	}
	if err := waitContext(ctx, r.done); err != nil {
		return Result{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.result, r.waitErr
}

// Stop asks the provider process to finish and waits until it exits or ctx is
// canceled. A false force value requests graceful termination; true forces the
// process to quit. A completed process returns nil.
func (r *Conversation) Stop(ctx context.Context, force bool) error {
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-r.done:
		return nil
	default:
	}
	stopErr := r.client.stopProcess(ctx, r, force)
	waitErr := waitContext(ctx, r.done)
	if waitErr != nil {
		return errors.Join(stopErr, waitErr)
	}
	r.mu.Lock()
	captureErr := r.captureErr
	r.mu.Unlock()
	return errors.Join(stopErr, captureErr)
}

func (r *Conversation) capture(reader io.Reader, typ EventType) {
	r.captureLines(reader, typ, nil)
}

func (r *Conversation) captureRPC(reader io.Reader, handleLine func(string)) {
	r.captureLines(reader, EventStdout, handleLine)
}

func (r *Conversation) captureLines(reader io.Reader, typ EventType, handleLine func(string)) {
	defer r.capWG.Done()
	err := scanLines(&drainingCaptureReader{Reader: reader, detached: &r.captureDetached}, typ, func(event Event) {
		r.captureMu.RLock()
		defer r.captureMu.RUnlock()
		if r.captureDetached.Load() {
			return
		}
		r.emit(event)
		if handleLine != nil {
			handleLine(event.Data)
		}
	})
	r.captureMu.RLock()
	detached := r.captureDetached.Load()
	if err != nil && !detached {
		r.setCaptureError(fmt.Errorf("capture %s: %w", typ, err))
	}
	r.captureMu.RUnlock()
	if detached {
		// A scanner limit can stop scanning buffered data after detachment.
		// Continue draining without retaining output until EOF or a read error;
		// neither belongs to the already completed conversation's result.
		if _, err := io.Copy(io.Discard, reader); err != nil {
			return // Late read errors end draining without changing the completed result.
		}
	}
}

func (r *Conversation) wait() {
	processErr := r.proc.Wait()
	// a stopped turn also ends what its CLI started outside the CLI's process group. A
	// turn that ends normally leaves them running until Client.Close.
	if r.wasStopped() {
		r.mu.Lock()
		children := r.stopChildren
		r.mu.Unlock()
		// The owner mark finds what the CLI started anywhere; the list finds its
		// children that run without the mark, such as the commands Codex runs
		// after an approval, which do not get the CLI's environment.
		if err := errors.Join(proc.KillOwned(r.processOwner()), proc.KillRefs(children)); err != nil {
			r.setCaptureError(fmt.Errorf("end processes left by the stopped conversation: %w", err))
		}
	}
	// Detached children can retain the capture pipes after the provider exits.
	// After the grace period stop publishing output, but keep draining the
	// inherited pipes so a writing descendant can survive until explicit Close.
	captured := make(chan struct{})
	go func() { r.capWG.Wait(); close(captured) }()
	timer := time.NewTimer(250 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-captured:
	case <-timer.C:
		r.captureMu.Lock()
		r.captureDetached.Store(true)
		r.captureMu.Unlock()
		r.client.retainCapture(r.proc, captured)
	}
	r.stopInteractions()
	if r.claudeRPC != nil {
		r.claudeRPC.DropUnansweredSteers()
	}
	if r.piRPC != nil && !r.piRPC.Completed() {
		r.setProtocolError(errors.New("unexpected pi rpc EOF before session state was captured"))
	}
	// a message that Claude Code took but never read goes back to its sender.
	if r.claudeRPC != nil && !r.wasStopped() {
		r.claudeRPC.DropUnansweredSteers()
	}
	if r.claudeRPC != nil && !r.claudeRPC.Completed() && !r.wasStopped() {
		r.setProtocolError(errors.New("unexpected claude stream-json EOF before result"))
	}
	if r.codexRPC != nil {
		r.codexRPC.EndGoals()
	}
	if r.codexRPC != nil && !r.codexRPC.Completed() && !r.wasStopped() {
		r.setProtocolError(errors.New("unexpected codex app-server EOF before turn completion"))
	}
	if r.cursorSDK != nil && !r.cursorSDK.Completed() && !r.wasStopped() {
		r.setProtocolError(errors.New("the Cursor SDK worker ended before the run did"))
	}
	if r.acpRPC != nil && !r.acpRPC.Completed() && !r.wasStopped() {
		r.setProtocolError(fmt.Errorf("unexpected %s ACP EOF before turn completion", r.req.Provider))
	}
	activityStatus := StatusCompleted
	if r.wasStopped() {
		activityStatus = StatusStopped
	} else {
		r.mu.Lock()
		failed := processErr != nil || r.protocolErr != nil || r.captureErr != nil
		r.mu.Unlock()
		if failed {
			activityStatus = StatusFailed
		}
	}
	r.settleActivities(activityStatus, time.Now())
	finishedAt := time.Now()
	code := exitCodeFromError(processErr)
	r.mu.Lock()
	if r.expectedShutdown || r.stopped {
		processErr = nil
	}
	waitErr := errors.Join(processErr, r.protocolErr, r.captureErr)
	if r.stopped {
		waitErr = errors.Join(ErrStopped, r.captureErr)
	}
	r.result.Message = r.streamMessage()
	if !r.req.DiscardOutput {
		r.result.Output = r.stdout.String()
	}
	r.stdout = bytes.Buffer{}
	r.result.Stderr = r.stderr.takeString()
	r.result.StderrTruncated = r.stderr.truncated
	if r.protocolErr != nil && !strings.Contains(r.result.Stderr, r.protocolErr.Error()) {
		if r.result.Stderr != "" && !strings.HasSuffix(r.result.Stderr, "\n") {
			r.result.Stderr += "\n"
		}
		r.result.Stderr += r.protocolErr.Error() + "\n"
	}
	r.result.ExitCode = code
	r.result.ExitOK = waitErr == nil
	r.result.StartedAt = r.startedAt
	r.result.FinishedAt = finishedAt
	r.result.Duration = processDuration(r.startedAt, finishedAt)
	r.waitErr = waitErr
	r.finished = true
	result := r.result
	r.mu.Unlock()
	if errors.Is(waitErr, ErrSessionBusy) {
		r.appendSimpleStreamEvent(SessionBusyEvent{Continuation: r.req.Continuation})
	}
	r.finishProcessStream(waitErr, result.ExitCode, finishedAt)
	if waitErr != nil {
		r.emit(Event{Type: EventExit, Time: finishedAt, Data: fmt.Sprintf("exit=%d error=%v", code, waitErr)})
	} else {
		r.emit(Event{Type: EventExit, Time: finishedAt, Data: "exit=0"})
	}
	r.finishHooks(result)
	r.runCancel()
	r.markReady()
	r.finishLifecycle()
}

func (r *Conversation) finishLifecycle() {
	if r.client != nil {
		r.client.processFinished(r)
	}
	r.closeEvents()
	r.closeStream()
	close(r.done)
}

func (r *Conversation) updatePiConversation(sessionID string) error {
	r.captureContinuation(sessionID)
	return nil
}

func (r *Conversation) updateCodexConversation(threadID string) error {
	r.captureContinuation(threadID)
	return nil
}

func (r *Conversation) updateACPSession(sessionID string) error {
	r.captureContinuation(sessionID)
	// The session is open and has no prompt yet, so the follow misses no child.
	if r.req.FollowSubagents {
		r.followSubagents.Do(func() { r.startSubagentFollow(sessionID) })
	}
	return nil
}

func (r *Conversation) captureContinuation(id string) {
	if id == "" {
		return
	}
	continuation := Continuation(id)
	r.mu.Lock()
	r.result.Continuation = continuation
	emit := !r.continuationSent
	if emit {
		r.continuationSent = true
	}
	r.mu.Unlock()
	if !emit {
		return
	}
	r.deliverStreamOperation(func() string {
		r.streamMu.Lock()
		defer r.streamMu.Unlock()
		r.appendStreamLocked(ContinuationEvent{Continuation: continuation})
		return ""
	})
}

func (r *Conversation) appendCodexActivity(event providercodex.Activity) {
	r.appendActivityAtCurrentText(ActivityEvent{
		ID: "codex:" + event.ID, ThreadID: ThreadID(event.ThreadID), Kind: ActivityKind(event.Kind), Status: Status(event.Status),
		Label: event.Label, Detail: event.Detail, ExitCode: event.ExitCode, Diff: event.Diff, MCP: event.MCP, Time: time.Now(),
	})
}

func (r *Conversation) appendACPActivity(event provideracp.Activity) {
	r.appendActivityAtCurrentText(ActivityEvent{
		ID: string(r.req.Provider) + ":" + event.ID, Kind: ActivityKind(event.Kind), Status: Status(event.Status),
		Label: event.Label, Detail: event.Detail, Tool: event.Tool, Steps: taskSteps(event.Steps), Time: time.Now(),
	})
}

func (r *Conversation) completeCodex(completion providercodex.Completion) {
	r.completeProviderTurn(providerCompletion{Status: completion.Status, Err: completion.Err})
}

func (r *Conversation) completeACP(completion provideracp.Completion) {

	if follow := r.antigravityFollow.Load(); follow != nil {
		follow.stopRunning()
	}
	r.completeProviderTurn(providerCompletion{Status: completion.Status, Err: completion.Err})
}

// providerCompletion is the terminal turn state reported by a managed protocol.
type providerCompletion struct {
	Status string
	Err    error
}

// completeProviderTurn settles a conversation whose provider process stays alive
// after its final turn, so a3 asks the process to exit.
func (r *Conversation) completeProviderTurn(completion providerCompletion) {
	externallyStopped := r.wasStopped()
	if completion.Err != nil {
		r.setProtocolError(completion.Err)
	}
	if completion.Status == string(StatusStopped) {
		r.markStopped()
	}
	if externallyStopped {
		return
	}
	r.shutdownProvider()
}

func (r *Conversation) prepareStop() (bool, error) {
	r.markStopped()
	r.cancelInteractions()
	var handled bool
	var stopErr error
	if r.acpRPC != nil {
		handled = true
		if err := r.acpRPC.Stop(); err != nil {
			r.setProtocolError(fmt.Errorf("cancel %s ACP session: %w", r.req.Provider, err))
			stopErr = errors.Join(stopErr, err)
		}
	}
	if r.codexRPC != nil {
		handled = true
		if err := r.codexRPC.Stop(); err != nil {
			r.setProtocolError(fmt.Errorf("interrupt codex turn: %w", err))
			stopErr = errors.Join(stopErr, err)
		}
	}
	if r.cursorSDK != nil {
		handled = true
		if err := r.cursorSDK.Stop(); err != nil {
			r.setProtocolError(fmt.Errorf("cancel the Cursor run: %w", err))
			stopErr = errors.Join(stopErr, err)
		}
	}
	if r.claudeRPC != nil {
		handled = true
		if err := r.claudeRPC.Stop(); err != nil {
			r.setProtocolError(fmt.Errorf("stop claude stream: %w", err))
			stopErr = errors.Join(stopErr, err)
		}
	}
	if r.piRPC != nil {
		handled = true
		if err := r.piRPC.Stop(); err != nil {
			r.setProtocolError(fmt.Errorf("stop pi session: %w", err))
			stopErr = errors.Join(stopErr, err)
		}
	}
	if r.testEchoRPC != nil {
		handled = true
		if err := r.testEchoRPC.Stop(); err != nil {
			r.setProtocolError(fmt.Errorf("stop testecho interaction: %w", err))
			stopErr = errors.Join(stopErr, err)
		}
	}
	return handled, stopErr
}

// shutdownProvider asks a long-lived provider process to exit after its final
// turn has settled. The exit is expected, so it does not fail the conversation.
func (r *Conversation) shutdownProvider() {
	r.mu.Lock()
	if r.expectedShutdown {
		r.mu.Unlock()
		return
	}
	r.expectedShutdown = true
	subprocess := r.proc
	r.mu.Unlock()
	if subprocess == nil {
		return
	}
	// ACP agents close down on their own once a3 closes their input, so the
	// process may already be gone. That is the outcome this asks for.
	if err := subprocess.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		r.setProtocolError(fmt.Errorf("stop %s process: %w", r.req.Provider, err))
	}
}

func (r *Conversation) markStopped() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.finished {
		return false
	}
	r.stopped = true
	return true
}

func (r *Conversation) modelName() string {
	if r.req.Model != "" {
		return r.req.Model
	}
	return explicitModelNameFromArgs(r.req.ExtraArgs)
}

func explicitModelNameFromArgs(args []string) string {
	skipNext := false
	for i, arg := range args {
		if skipNext {
			skipNext = false
			continue
		}
		if arg == "--model" {
			if i+1 >= len(args) {
				return ""
			}
			value := args[i+1]
			if value == "" || strings.HasPrefix(value, "-") {
				continue
			}
			return value
		}
		if strings.HasPrefix(arg, "--model=") {
			return strings.TrimPrefix(arg, "--model=")
		}
		if argConsumesValue(arg) {
			skipNext = true
		}
	}
	return ""
}

func argConsumesValue(arg string) bool {
	switch arg {
	case "-p", "--prompt", "--resume", "--session":
		return true
	default:
		return false
	}
}

func (r *Conversation) wasStopped() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stopped
}

func (r *Conversation) setProtocolError(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.protocolErr == nil {
		r.protocolErr = err
	}
}

func (r *Conversation) setCaptureError(err error) {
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

func (r *Conversation) emit(ev Event) {
	r.mu.Lock()
	if r.eventsClosed {
		r.mu.Unlock()
		return
	}
	switch ev.Type {
	case EventStdout:
		if !r.req.DiscardOutput {
			r.stdout.WriteString(ev.Data)
			r.stdout.WriteByte('\n')
		}
	case EventStderr:
		r.stderr.writeLine(ev.Data)
	}
	select {
	case r.events <- ev:
	default:
	}
	r.mu.Unlock()
	if ev.Type == EventStdout && r.req.OnStdoutLine != nil {
		r.stdoutHookMu.Lock()
		r.req.OnStdoutLine(ev.Data)
		r.stdoutHookMu.Unlock()
	}
	// Runtimes that own their whole protocol project stream content from their
	// own callbacks, so raw lines must not be parsed a second time.
	if r.codexRPC == nil && r.acpRPC == nil && r.cursorSDK == nil {
		r.appendStreamFromEvent(ev)
	}
	r.activityHooks(ev)
}

func (r *Conversation) closeEvents() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.eventsClosed {
		return
	}
	r.eventsClosed = true
	close(r.events)
}

func (r *Conversation) startHooks(ctx context.Context, startedAt time.Time) {
	if len(r.hooks) == 0 {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	baseCtx := context.WithoutCancel(ctx)
	info := ConversationInfo{
		ID:              r.id,
		Name:            r.req.Name,
		Provider:        r.req.Provider,
		ModelName:       r.modelName(),
		Prompt:          r.req.Prompt,
		Workdir:         r.spec.Workdir,
		CommandPath:     r.spec.Path,
		CommandArgCount: len(r.spec.Args),
		StartedAt:       startedAt,
		UpdatedAt:       startedAt,
		PID:             r.pid(),
		PGID:            r.pgid(),
		Status:          "running",
		Continuation:    r.req.Continuation,
		Tags:            cloneStringMap(r.req.Tags),
	}
	event := LifecycleEvent{Kind: LifecycleStarted, Started: info}
	r.hookMu.Lock()
	defer r.hookMu.Unlock()
	r.hookCtxs = make([]context.Context, len(r.hooks))
	for i, hooks := range r.hooks {
		r.hookCtxs[i] = safeHook(hooks, baseCtx, event)
	}
}

func (r *Conversation) activityHooks(activity Event) {
	if len(r.hooks) == 0 {
		return
	}
	r.notifyHooks(LifecycleEvent{Kind: LifecycleActivity, Activity: activity})
}

func (r *Conversation) finishHooks(result Result) {
	if len(r.hooks) == 0 {
		return
	}
	r.notifyHooks(LifecycleEvent{Kind: LifecycleFinished, Finished: result})
}

func (r *Conversation) notifyHooks(event LifecycleEvent) {
	r.hookMu.Lock()
	defer r.hookMu.Unlock()
	for i, hooks := range r.hooks {
		r.hookCtxs[i] = safeHook(hooks, r.hookContext(i), event)
	}
}

func (r *Conversation) hookContext(index int) context.Context {
	if index < len(r.hookCtxs) && r.hookCtxs[index] != nil {
		return r.hookCtxs[index]
	}
	return context.Background()
}

func (b *boundedTailBuffer) Len() int { return len(b.String()) }

func taskSteps(steps []providers.TaskStep) []TaskStep {
	if steps == nil {
		return nil
	}
	out := make([]TaskStep, len(steps))
	for i, step := range steps {
		out[i] = TaskStep{Text: step.Text, Status: TaskStatus(step.Status)}
	}
	return out
}
