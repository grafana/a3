// Package codexapp owns the private Codex app-server JSON-RPC protocol used by
// a3's provider-neutral process API.
package codexapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/grafana/a3/internal/providers"
)

// Config contains the provider-neutral values needed to start one Codex turn.
type Config struct {
	Goal           *providers.GoalAction
	ForkOnBusy     bool
	GroupQuestions bool
	Prompt         string
	Workdir        string
	Conversation   string
	Model          string
	Sandbox        string
	// Ephemeral starts a fresh thread that the app server neither persists nor
	// reports back as a resumable conversation.
	Ephemeral bool
	// Config holds config.toml overrides sent with thread/start or
	// thread/resume.
	Config map[string]any
	// DeveloperInstructions are appended to Codex's own instructions.
	DeveloperInstructions string
	// ApprovalPolicy is sent in thread/start or thread/resume. Empty sends
	// "on-request".
	ApprovalPolicy string
	// ApprovalsReviewer is sent in thread/start or thread/resume when set.
	ApprovalsReviewer string
	// Compact sends thread/compact/start for the resumed thread instead of
	// a turn, and completes when Codex reports the thread compacted.
	Compact bool
	// CollaborationMode sends turn/start in Codex's "plan" or "default"
	// mode, with the thread's model and effort.
	CollaborationMode string
	// RevertBeforeTurn sends thread/revert for the resumed thread, to before
	// this turn ID, and starts the turn once Codex answers.
	RevertBeforeTurn string
	// ImagePaths are absolute image paths sent as localImage items after the
	// text of the turn.
	ImagePaths []string
	// Skills are sent as skill items after the text of the turn.
	Skills []Skill
}

// Skill is a skill item of a turn: Codex reads its SKILL.md at path.
type Skill struct {
	Name string
	Path string
}

// Text is an internal assistant delta.
type Text struct {
	ID       string
	ThreadID string
	Delta    string
}

// Activity is an internal normalized activity update. The public a3 package
// owns the exported enum types and validates this mapping at its boundary.
type Activity struct {
	ID       string
	ThreadID string
	Kind     string
	Status   string
	Label    string
	Detail   string
	// ExitCode is a finished command's exit code.
	ExitCode *int
	// Diff is a file change's unified diff.
	Diff string
	// MCP is an MCP tool call's server, tool, arguments, result and view.
	MCP *providers.MCPCall
}

// Thread is an internal child-thread lifecycle snapshot.
type Thread struct {
	ID       string
	ParentID string
	Status   string
	// Title names the thread for the user, such as the agent's name.
	Title string
}

// Completion describes the terminal Codex turn state.
type Completion struct {
	Status string
	Err    error
}

// Callbacks connect protocol events to a3 process capture.
type Callbacks struct {
	Goal   func(*providers.Goal)
	Thread func(Thread)
	Text   func(Text)
	// Reasoning receives reasoning summary deltas.
	Reasoning func(Text)
	// TextEnd receives the end of an assistant message that Codex marks as
	// mid-turn commentary, so more work follows before the turn ends. Its
	// Delta is empty.
	TextEnd func(Text)
	// ContextUsage receives each thread's context window after a model call.
	ContextUsage func(providers.ContextUsage)
	Activity     func(Activity)
	Interaction  func(Interaction)
	Conversation func(string) error
	Complete     func(Completion)
	Error        func(error)
}

// Runtime manages one initialized app-server connection and one turn.
type Runtime struct {
	stdin     io.Writer
	config    Config
	callbacks Callbacks

	writeMu          sync.Mutex
	mu               sync.Mutex
	nextID           int64
	threadID         string
	turnID           string
	active           map[string]Activity
	threads          map[string]Thread
	serverRequests   map[string]serverRequestLifecycle
	settled          bool
	interruptPending bool
	// steers waits for the answer to each turn/steer request.
	steers    map[string]chan error
	started   bool
	steerWait chan struct{}
	// childTurns is the running turn of each child thread, and threadStops waits for the
	// answer to each child's turn/interrupt.
	childTurns  map[string]string
	threadStops map[string]chan error
	// mcpRequests waits for the answers to MCPRequest, by request ID.

	mcpRequests map[string]chan rpcMessage
	// revert is the pending thread/revert request and the thread response that starts the
	// turn once it is answered.
	revertID     string
	revertThread threadResponse
	// fork is the pending thread/fork request that replaces a refused
	// thread/resume, and the refusal reported if the fork fails too.

	forkID      string
	forkRefusal string
	// messageText records items that already emitted text, including completed
	// messages without deltas. Keep the keys until the turn settles.
	messageText map[messageKey]bool
	// commandOutputs is each running command's output so far, and emitMu orders activity
	// callbacks, so that a delayed output update never comes after the command's end.
	// emitMu is taken before mu.
	commandOutputs map[string]*runningOutput
	emitMu         sync.Mutex
	// consecutiveStrayLines counts back-to-back non-JSON-RPC stdout lines; a routable
	// message resets it, and exceeding maxConsecutiveStrayLines fails the runtime.
	consecutiveStrayLines int
	goal                  *providers.Goal
	goalActivating        bool
	goalActivationDone    chan struct{}
	goalEnded             bool
	goalRequests          map[string]pendingGoalRequest
	goalThread            threadResponse
	goalActivate          bool
	goalInterrupted       bool
	goalHeld              bool
	goalTimer             *time.Timer
	goalGeneration        uint64
	goalEmitMu            sync.Mutex
}

type messageKey struct {
	threadID string
	itemID   string
}

const maxConsecutiveStrayLines = 100

// takeRevert reports the answer to the pending thread/revert request.
func (r *Runtime) takeRevert(id json.RawMessage) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.revertID == "" || strings.TrimSpace(string(id)) != r.revertID {
		return false
	}
	r.revertID = ""
	return true
}

// takeFork reports the refused resume that the pending thread/fork request
// replaces, when id answers it.
func (r *Runtime) takeFork(id json.RawMessage) (refusal string, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.forkID == "" || strings.TrimSpace(string(id)) != r.forkID {
		return "", false
	}
	r.forkID = ""
	return r.forkRefusal, true
}

// forkRefusedThread continues the turn in a fork of the thread that another
// Codex client holds open: thread/fork reads the saved thread without taking
// its write lock. The fork drops the turns before RevertBeforeTurn itself, so
// no thread/revert follows it.
func (r *Runtime) forkRefusedThread(refusal error) {
	params := r.threadParams()
	params["threadId"] = r.config.Conversation
	if r.config.RevertBeforeTurn != "" {
		params["beforeTurnId"] = r.config.RevertBeforeTurn
	}
	id := r.takeID()
	r.mu.Lock()
	r.forkID = strconv.FormatInt(id, 10)
	r.forkRefusal = refusal.Error()
	r.mu.Unlock()
	if err := r.writeRequest(id, "thread/fork", params); err != nil {
		r.fail(fmt.Errorf("write codex thread/fork: %w", err))
	}
}

// threadResponse is the part of the thread/start or thread/resume answer
// that starts the turn.
type threadResponse struct {
	Thread struct {
		ID string `json:"id"`
	} `json:"thread"`
	Model           string `json:"model"`
	ReasoningEffort string `json:"reasoningEffort"`
}

// New creates a Codex app-server runtime over stdin.
func New(stdin io.Writer, config Config, callbacks Callbacks) *Runtime {
	return &Runtime{
		stdin:          stdin,
		config:         config,
		callbacks:      callbacks,
		nextID:         3,
		active:         make(map[string]Activity),
		threads:        make(map[string]Thread),
		serverRequests: make(map[string]serverRequestLifecycle),
	}
}

// Start begins the mandatory initialize handshake.
func (r *Runtime) Start() error {
	if err := validateSandbox(r.config.Sandbox); err != nil {
		return err
	}
	if r.config.Compact && r.config.Conversation == "" {
		return errors.New("codex compaction needs a thread to resume")
	}
	if r.config.RevertBeforeTurn != "" && r.config.Conversation == "" {
		return errors.New("codex revert needs a thread to resume")
	}
	if r.config.Ephemeral && r.config.Conversation != "" {
		return errors.New("codex ephemeral threads cannot resume a conversation")
	}
	r.mu.Lock()
	r.started = true
	r.mu.Unlock()
	if err := r.writeRequest(1, "initialize", map[string]any{
		"clientInfo": map[string]any{
			"name":    "a3",
			"title":   "a3",
			"version": clientVersion(),
		},
		"capabilities": map[string]any{"experimentalApi": true},
	}); err != nil {
		r.mu.Lock()
		r.started = false
		r.wakeSteersLocked()
		r.mu.Unlock()
		return err
	}
	return nil
}

// HandleLine consumes one app-server JSONL record.
func (r *Runtime) HandleLine(line string) {
	if strings.TrimSpace(line) == "" {
		return
	}
	var message rpcMessage
	if err := json.Unmarshal([]byte(line), &message); err != nil {
		r.recordStrayLine(fmt.Errorf("decode codex app-server JSON-RPC: %w", err))
		return
	}
	if message.Method == "" && !hasRPCID(message.ID) {
		r.recordStrayLine(errors.New("decode codex app-server JSON-RPC: unroutable message"))
		return
	}
	r.resetStrayLines()
	// A refused steer leaves the turn running.
	if message.Method == "" && hasRPCID(message.ID) && (r.answerSteer(message) || r.answerThreadStop(message) || r.answerMCPRequest(message) || r.answerGoalRequest(message)) {
		return
	}
	if message.Error != nil {
		err := fmt.Errorf("codex app-server %s: %s", requestName(message.ID), message.Error.Message)

		if refusal, ok := r.takeFork(message.ID); ok {
			r.fail(sessionBusyError{err: fmt.Errorf("%s; thread/fork: %s", refusal, message.Error.Message)})
			return
		}
		if isResumeActiveWriterError(message.ID, r.config.Conversation, message.Error.Message) && !r.Completed() {
			if r.config.ForkOnBusy {
				r.forkRefusedThread(err)
			} else {
				r.fail(sessionBusyError{err: err})
			}
			return
		}
		r.fail(err)
		return
	}
	if message.Method != "" {
		if hasRPCID(message.ID) {
			if r.handleInteractionRequest(message.ID, message.Method, message.Params) {
				return
			}
			r.fail(fmt.Errorf("unsupported codex app-server request %q", message.Method))
			return
		}
		r.handleNotification(message.Method, message.Params)
		return
	}
	if hasRPCID(message.ID) {
		r.handleResponse(message.ID, message.Result)
	}
}

func (r *Runtime) recordStrayLine(err error) {
	r.mu.Lock()
	r.consecutiveStrayLines++
	exceeded := r.consecutiveStrayLines > maxConsecutiveStrayLines
	r.mu.Unlock()
	if exceeded {
		r.fail(err)
	}
}

func (r *Runtime) resetStrayLines() {
	r.mu.Lock()
	r.consecutiveStrayLines = 0
	r.mu.Unlock()
}

func hasRPCID(id json.RawMessage) bool {
	value := strings.TrimSpace(string(id))
	return value != "" && value != "null"
}

// Interrupt asks app-server to stop the active turn. If the handshake has not
// produced a turn yet, one interrupt is queued until the turn starts.
func (r *Runtime) Interrupt() error {
	if err := r.interruptGoal(); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.settled {
		return nil
	}
	if r.threadID == "" || r.turnID == "" {
		r.interruptPending = true
		return nil
	}
	return r.writeInterruptLocked()
}

func (r *Runtime) writeInterruptLocked() error {
	r.nextID++
	return r.writeRequest(r.nextID, "turn/interrupt", map[string]any{
		"threadId": r.threadID,
		"turnId":   r.turnID,
	})
}

// Stop interrupts the active turn when possible and terminalizes every open
// activity as stopped in deterministic ID order.
func (r *Runtime) Stop() error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	pauseErr := r.pauseActiveGoal(ctx)
	cancel()
	err := errors.Join(pauseErr, r.Interrupt())
	r.complete("stopped", nil)
	return err
}

// Completed reports whether a terminal turn notification was received.
func (r *Runtime) Completed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.settled
}

// startTurn compacts the thread, or starts the prompt's turn, once the thread is ready.
// split out of handleResponse, so a thread/revert can run first.
func (r *Runtime) startTurn(response threadResponse) {
	if r.config.Goal != nil {
		r.startGoalAction(response)
		return
	}
	r.startPromptTurn(response)
}

func (r *Runtime) startPromptTurn(response threadResponse) {
	if r.config.Compact {
		if err := r.writeRequest(3, "thread/compact/start", map[string]any{"threadId": response.Thread.ID}); err != nil {
			r.fail(fmt.Errorf("write codex thread/compact/start: %w", err))
		}
		return
	}
	input := []any{map[string]any{
		"type": "text",
		"text": r.config.Prompt,
	}}

	for _, path := range r.config.ImagePaths {
		input = append(input, map[string]any{"type": "localImage", "path": path})
	}

	for _, skill := range r.config.Skills {
		input = append(input, map[string]any{"type": "skill", "name": skill.Name, "path": skill.Path})
	}
	params := map[string]any{
		"threadId": response.Thread.ID,
		"input":    input,
	}
	if r.config.Model != "" {
		params["model"] = r.config.Model
	}
	if mode := r.config.CollaborationMode; mode != "" {
		model := r.config.Model
		if model == "" {
			model = response.Model
		}
		settings := map[string]any{"model": model}
		if response.ReasoningEffort != "" {
			settings["reasoning_effort"] = response.ReasoningEffort
		}
		params["collaborationMode"] = map[string]any{"mode": mode, "settings": settings}
	}
	if err := r.writeRequest(3, "turn/start", params); err != nil {
		r.fail(fmt.Errorf("write codex turn/start: %w", err))
	}
}

// threadParams are the settings sent with thread/start, thread/resume and thread/fork.
// split out of handleResponse, so a refused resume can fork with the same settings.
func (r *Runtime) threadParams() map[string]any {
	approvalPolicy := r.config.ApprovalPolicy
	if approvalPolicy == "" {
		approvalPolicy = "on-request"
	}
	params := map[string]any{"approvalPolicy": approvalPolicy}
	if r.config.ApprovalsReviewer != "" {
		params["approvalsReviewer"] = r.config.ApprovalsReviewer
	}
	if r.config.Workdir != "" {
		params["cwd"] = r.config.Workdir
	}
	if r.config.Sandbox != "" {
		params["sandbox"] = r.config.Sandbox
	}
	if len(r.config.Config) > 0 {
		params["config"] = r.config.Config
	}
	if r.config.DeveloperInstructions != "" {
		params["developerInstructions"] = r.config.DeveloperInstructions
	}
	return params
}

// handleThreadResponse starts the turn in the thread that thread/start, thread/resume
// or thread/fork answered, after a thread/revert when revert.  split out of
// handleResponse, so a thread/fork answer can start the turn too.
func (r *Runtime) handleThreadResponse(result json.RawMessage, revert bool) {
	var response threadResponse
	if err := json.Unmarshal(result, &response); err != nil || response.Thread.ID == "" {
		r.fail(errors.New("decode codex thread response: missing thread id"))
		return
	}
	r.mu.Lock()
	r.threadID = response.Thread.ID
	r.mu.Unlock()
	if !r.config.Ephemeral && r.callbacks.Conversation != nil {
		if err := r.callbacks.Conversation(response.Thread.ID); err != nil {
			r.fail(fmt.Errorf("capture codex conversation: %w", err))
			return
		}
	}

	if revert {
		id := r.takeID()
		r.mu.Lock()
		r.revertID = strconv.FormatInt(id, 10)
		r.revertThread = response
		r.mu.Unlock()
		if err := r.writeRequest(id, "thread/revert", map[string]any{
			"threadId": response.Thread.ID, "beforeTurnId": r.config.RevertBeforeTurn,
		}); err != nil {
			r.fail(fmt.Errorf("write codex thread/revert: %w", err))
		}
		return
	}
	r.startTurn(response)
}

func (r *Runtime) handleResponse(id json.RawMessage, result json.RawMessage) {

	if r.takeRevert(id) {
		r.startTurn(r.revertThread)
		return
	}

	if _, ok := r.takeFork(id); ok {
		if !r.Completed() {
			r.handleThreadResponse(result, false)
		}
		return
	}
	switch string(id) {
	case "1":
		if err := r.writeNotification("initialized", nil); err != nil {
			r.fail(fmt.Errorf("write codex initialized: %w", err))
			return
		}
		method := "thread/start"
		params := r.threadParams()
		if r.config.Ephemeral {
			params["ephemeral"] = true
		}
		if r.config.Conversation != "" {
			method = "thread/resume"
			params["threadId"] = r.config.Conversation
		}
		if err := r.writeRequest(2, method, params); err != nil {
			r.fail(fmt.Errorf("write codex %s: %w", method, err))
		}
	case "2":
		r.handleThreadResponse(result, r.config.RevertBeforeTurn != "")
	case "3":
		if r.config.Compact {
			// thread/compact/start returns nothing; thread/compacted ends it.
			return
		}
		var response struct {
			Turn struct {
				ID string `json:"id"`
			} `json:"turn"`
		}
		if err := json.Unmarshal(result, &response); err != nil || response.Turn.ID == "" {
			r.fail(errors.New("decode codex turn response: missing turn id"))
			return
		}
		r.mu.Lock()
		r.turnID = response.Turn.ID
		r.wakeSteersLocked()
		interrupt := r.interruptPending && !r.settled
		r.interruptPending = false
		var interruptErr error
		if interrupt {
			interruptErr = r.writeInterruptLocked()
		}
		r.mu.Unlock()
		if interruptErr != nil {
			r.fail(fmt.Errorf("write codex turn/interrupt: %w", interruptErr))
		}
		r.activateGoal()
	}
}

func validateSandbox(sandbox string) error {
	switch sandbox {
	case "", "read-only", "workspace-write", "danger-full-access":
		return nil
	default:
		return fmt.Errorf("unsupported codex sandbox %q", sandbox)
	}
}

func (r *Runtime) handleNotification(method string, params json.RawMessage) {
	switch method {
	case "serverRequest/resolved":
		var event struct {
			RequestID json.RawMessage `json:"requestId"`
		}
		if json.Unmarshal(params, &event) == nil && hasRPCID(event.RequestID) {
			r.resolveServerRequest(event.RequestID)
		}
	case "item/agentMessage/delta":
		var event struct {
			ThreadID string `json:"threadId"`
			ItemID   string `json:"itemId"`
			Delta    string `json:"delta"`
		}
		if json.Unmarshal(params, &event) == nil && event.Delta != "" {
			r.emitMessageText(event.ThreadID, event.ItemID, event.Delta, false)
		}
	case "item/commandExecution/outputDelta":
		// A running command shows its output as it comes, not only at the end.
		var event struct {
			ItemID string `json:"itemId"`
			Delta  string `json:"delta"`
		}
		if json.Unmarshal(params, &event) == nil && event.Delta != "" {
			r.appendCommandOutput(event.ItemID, event.Delta)
		}
	case "item/reasoning/summaryTextDelta", "item/reasoning/textDelta":
		// Each summary section and each raw reasoning part is its own block, so the sections
		// do not run together.
		var event struct {
			ThreadID     string `json:"threadId"`
			ItemID       string `json:"itemId"`
			Delta        string `json:"delta"`
			SummaryIndex int    `json:"summaryIndex"`
			ContentIndex int    `json:"contentIndex"`
		}
		if json.Unmarshal(params, &event) == nil && event.Delta != "" && r.callbacks.Reasoning != nil {
			r.announceThread(event.ThreadID)
			id := fmt.Sprintf("%s:summary:%d", event.ItemID, event.SummaryIndex)
			if method == "item/reasoning/textDelta" {
				id = fmt.Sprintf("%s:content:%d", event.ItemID, event.ContentIndex)
			}
			r.callbacks.Reasoning(Text{ID: id, ThreadID: r.publicThreadID(event.ThreadID), Delta: event.Delta})
		}
	case "thread/tokenUsage/updated":
		// The context holds the latest call's prompt and reply.
		var event struct {
			ThreadID   string `json:"threadId"`
			TokenUsage struct {
				Last struct {
					InputTokens int `json:"inputTokens"`
					TotalTokens int `json:"totalTokens"`
				} `json:"last"`
				ModelContextWindow int `json:"modelContextWindow"`
			} `json:"tokenUsage"`
		}
		if json.Unmarshal(params, &event) == nil && r.callbacks.ContextUsage != nil {
			r.callbacks.ContextUsage(providers.ContextUsage{
				ThreadID: r.publicThreadID(event.ThreadID),
				Used:     event.TokenUsage.Last.TotalTokens,
				Input:    event.TokenUsage.Last.InputTokens,
				Limit:    event.TokenUsage.ModelContextWindow,
			})
		}
	case "thread/started":
		var event struct {
			Thread struct {
				ID string `json:"id"`
			} `json:"thread"`
		}
		if json.Unmarshal(params, &event) != nil || event.Thread.ID == "" {
			return
		}
		if r.threadID != "" && event.Thread.ID != r.threadID {
			r.ensureThread(event.Thread.ID, "", "running")
			return
		}
		if r.threadID == "" {
			r.threadID = event.Thread.ID
		}
		if !r.config.Ephemeral && r.callbacks.Conversation != nil {
			if err := r.callbacks.Conversation(event.Thread.ID); err != nil {
				r.fail(fmt.Errorf("capture codex conversation: %w", err))
			}
		}
	case "item/started", "item/completed":
		var event struct {
			ThreadID string `json:"threadId"`
			Item     item   `json:"item"`
		}
		if json.Unmarshal(params, &event) != nil {
			return
		}
		r.observeThreads(event.Item)
		if method == "item/completed" && event.Item.Type == "agentMessage" {
			r.emitMessageText(event.ThreadID, event.Item.ID, completedAgentMessageText(event.Item), true)
		}
		if method == "item/completed" && endsCommentary(event.Item) && r.callbacks.TextEnd != nil {
			r.announceThread(event.ThreadID)
			r.callbacks.TextEnd(Text{ID: event.Item.ID, ThreadID: r.publicThreadID(event.ThreadID)})
		}
		activity, ok := normalizeItem(event.Item, method == "item/completed")
		if !ok {
			return
		}
		r.announceThread(event.ThreadID)
		activity.ThreadID = r.publicThreadID(event.ThreadID)
		r.trackActivity(activity)
	case "turn/plan/updated":
		// the turn's plan is the task list; each update replaces it.
		var event struct {
			ThreadID string `json:"threadId"`
			TurnID   string `json:"turnId"`
			Plan     []struct {
				Step   string `json:"step"`
				Status string `json:"status"`
			} `json:"plan"`
		}
		if json.Unmarshal(params, &event) != nil {
			return
		}
		steps := make([]providers.TaskStep, 0, len(event.Plan))
		for _, step := range event.Plan {
			if status, ok := providers.TaskStatus(step.Status); ok {
				steps = append(steps, providers.TaskStep{Text: step.Step, Status: status})
			}
		}
		tasks, ok := providers.TaskListActivity("tasks:"+event.TurnID, "completed", steps)
		if !ok {
			return
		}
		r.announceThread(event.ThreadID)
		r.trackActivity(Activity{
			ID: tasks.ID, ThreadID: r.publicThreadID(event.ThreadID), Kind: tasks.Kind, Status: tasks.Status,
			Label: tasks.Label, Detail: tasks.Detail,
		})
	case "thread/compacted":
		if r.config.Compact {
			r.complete("completed", nil)
		}
	case "thread/goal/updated", "thread/goal/cleared":
		r.handleGoalNotification(method, params)
	case "turn/started":
		if r.controlOnlyGoal() {
			return
		}
		r.adoptGoalTurn(params)
		r.observeChildTurn(method, params)
	case "turn/completed":
		if r.controlOnlyGoal() {
			return
		}
		r.observeChildTurn(method, params)
		var event struct {
			ThreadID string `json:"threadId"`
			Turn     struct {
				Status string `json:"status"`
				Error  *struct {
					Message string `json:"message"`
				} `json:"error"`
			} `json:"turn"`
		}
		if json.Unmarshal(params, &event) != nil {
			r.fail(errors.New("decode codex turn/completed"))
			return
		}
		if r.threadID != "" && event.ThreadID != "" && r.publicThreadID(event.ThreadID) != "" {
			r.ensureThread(event.ThreadID, "", normalizeStatus(event.Turn.Status, true))
			return
		}
		var err error
		if event.Turn.Error != nil && event.Turn.Error.Message != "" {
			err = errors.New(event.Turn.Error.Message)
		}
		if event.Turn.Status == "completed" && err == nil && r.holdGoalTurn() {
			return
		}
		r.complete(event.Turn.Status, err)
	case "error":
		var event struct {
			WillRetry bool `json:"willRetry"`
			Error     struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(params, &event) == nil && !event.WillRetry {
			r.fail(fmt.Errorf("codex app-server: %s", event.Error.Message))
		}
	}
}

// emitMessageText uses completed text only when no nonempty delta arrived.
// Replaying a completed snapshot after streamed text would duplicate the reply.
func (r *Runtime) emitMessageText(threadID, itemID, text string, completed bool) {
	if text == "" || (completed && itemID == "") {
		return
	}
	key := messageKey{threadID: r.publicThreadID(threadID), itemID: itemID}
	r.mu.Lock()
	if r.settled || (completed && r.messageText[key]) {
		r.mu.Unlock()
		return
	}
	if r.messageText == nil {
		r.messageText = make(map[messageKey]bool)
	}
	r.messageText[key] = true
	r.mu.Unlock()
	r.announceThread(threadID)
	if r.callbacks.Text != nil {
		r.callbacks.Text(Text{ID: itemID, ThreadID: r.publicThreadID(threadID), Delta: text})
	}
}

type item struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Status  string `json:"status"`
	Text    string `json:"text"`
	Command string `json:"command"`
	Cwd     string `json:"cwd"`
	// AggregatedOutput is a finished command's output.
	AggregatedOutput string `json:"aggregatedOutput"`
	// ExitCode is a finished command's exit code; null while it runs.
	ExitCode *int   `json:"exitCode"`
	Server   string `json:"server"`
	Tool     string `json:"tool"`
	Prompt   string `json:"prompt"`
	Query    string `json:"query"`
	Path     string `json:"path"`
	// Result is an MCP tool call's result, or an image generation's image as
	// base64.
	Result json.RawMessage `json:"result"`
	// SavedPath and RevisedPrompt are an image generation's file and the
	// prompt the model drew from.
	SavedPath     string `json:"savedPath"`
	RevisedPrompt string `json:"revisedPrompt"`
	// Arguments, MCPAppResourceURI and MCPAppUI are an MCP tool call's.
	Arguments         json.RawMessage `json:"arguments"`
	MCPAppResourceURI string          `json:"mcpAppResourceUri"`
	MCPAppUI          *struct {
		ResourceURI string `json:"resourceUri"`
	} `json:"mcpAppUi"`
	// AppContext names the ChatGPT app of an MCP tool call through the
	// codex_apps server, such as Slack, and the app's action.
	AppContext *struct {
		AppName    string `json:"appName"`
		ActionName string `json:"actionName"`
	} `json:"appContext"`
	DurationMS        int64    `json:"durationMs"`
	SenderThreadID    string   `json:"senderThreadId"`
	ReceiverThreadIDs []string `json:"receiverThreadIds"`
	AgentThreadID     string   `json:"agentThreadId"`
	AgentKind         string   `json:"kind"`
	// AgentPath and AgentNickname name a subagent, as "/root/read_file".
	AgentPath     string `json:"agentPath"`
	AgentNickname string `json:"agentNickname"`
	AgentsStates  map[string]struct {
		Status string `json:"status"`
	} `json:"agentsStates"`
	Changes []fileUpdateChange `json:"changes"`
	// Phase is an assistant message's "commentary", "partial_answer" or
	// "final_answer". Some models leave it out.
	Phase string `json:"phase"`
	// Delivery is "async" for mid-turn messages sent as a completed
	// agentMessage without streaming deltas. Questions carries any structured
	// questions attached to an async message.
	Delivery  string                   `json:"delivery"`
	Questions []asyncUserInputQuestion `json:"questions"`
}

type asyncUserInputQuestion struct {
	Title   string   `json:"title"`
	Options []string `json:"options"`
}

func (r *Runtime) publicThreadID(id string) string {
	if id == "" || id == r.threadID {
		return ""
	}
	return id
}

func (r *Runtime) ensureThread(id, parentID, status string) {
	r.ensureNamedThread(id, parentID, status, "")
}

// ensureNamedThread is ensureThread with the thread's title. An empty title
// keeps the one an earlier event gave.
func (r *Runtime) ensureNamedThread(id, parentID, status, title string) {
	id = r.publicThreadID(id)
	if id == "" {
		return
	}
	parentID = r.publicThreadID(parentID)
	if status == "" {
		status = "running"
	}
	next := Thread{ID: id, ParentID: parentID, Status: status, Title: title}
	if previous, ok := r.threads[id]; ok {
		if next.ParentID == "" {
			next.ParentID = previous.ParentID
		}
		if next.Title == "" {
			next.Title = previous.Title
		}
		if previous == next {
			return
		}
	}
	r.threads[id] = next
	if r.callbacks.Thread != nil {
		r.callbacks.Thread(next)
	}
}

func (r *Runtime) announceThread(id string) {
	id = r.publicThreadID(id)
	if id == "" {
		return
	}
	if _, ok := r.threads[id]; ok {
		return
	}
	r.ensureThread(id, "", "running")
}

func (r *Runtime) observeThreads(value item) {
	switch value.Type {
	case "collabAgentToolCall":
		for _, id := range value.ReceiverThreadIDs {
			status := "running"
			if state, ok := value.AgentsStates[id]; ok {
				status = normalizeThreadStatus(state.Status)
			} else if value.Tool == "closeAgent" && value.Status == "completed" {
				status = "stopped"
			}
			r.ensureThread(id, value.SenderThreadID, status)
		}
	case "subAgentActivity":
		r.ensureNamedThread(value.AgentThreadID, "", normalizeSubAgentActivity(value.AgentKind), subAgentTitle(value))
	}
}

// completedAgentMessageText returns the display text for a completed
// agentMessage, appending any attached async questions and all of their
// options so structured choices are never dropped.
func completedAgentMessageText(value item) string {
	trimmed := strings.TrimSpace(value.Text)
	var extra []string
	for _, q := range value.Questions {
		title := strings.TrimSpace(q.Title)
		var opts []string
		for _, opt := range q.Options {
			if opt = strings.TrimSpace(opt); opt != "" {
				opts = append(opts, opt)
			}
		}
		showTitle := title != "" && trimmed != title
		if !showTitle && len(opts) == 0 {
			continue
		}
		var b strings.Builder
		if showTitle {
			b.WriteString(title)
		}
		for _, opt := range opts {
			if b.Len() > 0 {
				b.WriteByte('\n')
			}
			b.WriteString("- ")
			b.WriteString(opt)
		}
		extra = append(extra, b.String())
	}
	if len(extra) == 0 {
		return value.Text
	}
	if trimmed == "" {
		return strings.Join(extra, "\n\n")
	}
	return value.Text + "\n\n" + strings.Join(extra, "\n\n")
}

// endsCommentary reports a completed assistant message after which the turn
// goes on: Codex marks it as commentary, a partial answer, or an async
// delivery. A final answer, or a message with no phase, may be the turn's last
// output.
func endsCommentary(value item) bool {
	return value.Type == "agentMessage" && value.ID != "" &&
		(value.Phase == "commentary" || value.Phase == "partial_answer" || value.Delivery == "async")
}

// subAgentTitle names a subagent by its nickname or the last part of its
// path, as "read_file" for "/root/read_file".
func subAgentTitle(value item) string {
	if value.AgentNickname != "" {
		return value.AgentNickname
	}
	if i := strings.LastIndex(value.AgentPath, "/"); i >= 0 {
		return value.AgentPath[i+1:]
	}
	return value.AgentPath
}

func normalizeThreadStatus(status string) string {
	switch status {
	case "completed":
		return "completed"
	case "errored", "failed":
		return "failed"
	case "interrupted", "shutdown", "stopped":
		return "stopped"
	default:
		return "running"
	}
}

// normalizeSubAgentActivity maps a subAgentActivity kind to a thread status. before it,
// a "completed" kind set a finished thread back to running.
func normalizeSubAgentActivity(kind string) string {
	switch kind {
	case "completed":
		return "completed"
	case "failed", "errored":
		return "failed"
	case "interrupted", "stopped", "shutdown":
		return "stopped"
	default:
		return "running"
	}
}

// maxCommandOutputBytes bounds a command's output in its activity, as the
// Claude adapter bounds a tool result.
const maxCommandOutputBytes = 2048

// ansiEscape matches terminal colour and cursor codes in command output.
var ansiEscape = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)

// commandOutput is a command's output for display: without terminal codes,
// and the end of it when it is long, where errors and results usually are.
func commandOutput(output string) string {
	output = strings.TrimSpace(ansiEscape.ReplaceAllString(output, ""))
	if len(output) <= maxCommandOutputBytes {
		return output
	}
	start := len(output) - maxCommandOutputBytes
	for start < len(output) && !utf8.RuneStart(output[start]) {
		start++
	}
	return "…" + output[start:]
}

func normalizeItem(value item, completed bool) (Activity, bool) {
	event := Activity{ID: value.ID, Status: normalizeStatus(value.Status, completed)}
	switch value.Type {
	case "reasoning":
		event.Kind, event.Label = "reasoning", "Reasoning"
	case "plan":
		event.Kind, event.Label = "plan", value.Text
	case "commandExecution":
		// the detail is the command's output, which the chat shows as its result, not its
		// working folder.
		event.Kind, event.Label, event.Detail = "command", value.Command, value.Cwd
		if output := commandOutput(value.AggregatedOutput); output != "" {
			event.Detail = output
		}
		event.ExitCode = value.ExitCode
	case "fileChange":
		event.Kind = "file-change"
		paths := make([]string, 0, len(value.Changes))
		for _, change := range value.Changes {
			paths = append(paths, change.Path)
		}
		event.Label = strings.Join(paths, ", ")
		event.Diff = changesDiff(value.Changes)
	case "mcpToolCall":
		event.Kind, event.Label = "tool", strings.TrimPrefix(value.Server+"/"+value.Tool, "/")
		event.MCP = mcpCallOf(value)
	case "dynamicToolCall":
		event.Kind, event.Label = "tool", value.Tool
	case "collabAgentToolCall":
		event.Kind, event.Label, event.Detail = "delegated-agent", value.Tool, value.Prompt
	case "subAgentActivity":
		// the item names the agent, not a tool.
		event.Kind, event.Label = "delegated-agent", subAgentTitle(value)
	case "webSearch":
		event.Kind, event.Label = "web-search", value.Query
	case "imageView":
		event.Kind, event.Label = "image", value.Path
	case "imageGeneration":
		// the label is the file Codex saved, not the image's base64.
		event.Kind, event.Label, event.Detail = "image-generation", value.SavedPath, value.RevisedPrompt
	case "sleep":
		event.Kind, event.Label = "waiting", fmt.Sprintf("Waiting %dms", value.DurationMS)
	case "contextCompaction":
		event.Kind, event.Label = "context", "Compacting context"
	default:
		return Activity{}, false
	}
	if event.ID == "" {
		return Activity{}, false
	}
	return event, true
}

func normalizeStatus(status string, completed bool) string {
	switch status {
	case "completed":
		return "completed"
	case "failed":
		return "failed"
	case "declined", "interrupted", "cancelled", "canceled", "stopped":
		return "stopped"
	case "inProgress", "running":
		return "running"
	default:
		if completed {
			return "completed"
		}
		return "running"
	}
}

// maxRunningOutputBytes bounds the output kept for a running command, more
// than commandOutput shows so that a terminal code cut at the start of the
// kept part does not reach the display.
const maxRunningOutputBytes = 4 * maxCommandOutputBytes

// commandOutputInterval is the least time between two output updates of a
// running command. Codex sends a delta for each read of the command's
// output, and each update carries the output so far.
const commandOutputInterval = 250 * time.Millisecond

// runningOutput is a running command's output so far, when its last update
// went out, and the timer of an update that waits for the interval.
type runningOutput struct {
	text  string
	sent  time.Time
	flush *time.Timer
}

// appendCommandOutput adds output to a running command and sends the
// command's activity with the output so far, or schedules it when the last
// update is too recent. An item that is not a running command, such as one
// that already ended, is ignored.
func (r *Runtime) appendCommandOutput(id, delta string) {
	r.emitMu.Lock()
	defer r.emitMu.Unlock()
	r.mu.Lock()
	activity, ok := r.active[id]
	if !ok || activity.Kind != "command" {
		r.mu.Unlock()
		return
	}
	if r.commandOutputs == nil {
		r.commandOutputs = make(map[string]*runningOutput)
	}
	output := r.commandOutputs[id]
	if output == nil {
		output = &runningOutput{}
		r.commandOutputs[id] = output
	}
	output.text += delta
	if len(output.text) > maxRunningOutputBytes {
		output.text = output.text[len(output.text)-maxRunningOutputBytes:]
	}
	if wait := commandOutputInterval - time.Since(output.sent); wait > 0 {
		if output.flush == nil {
			output.flush = time.AfterFunc(wait, func() { r.flushCommandOutput(id) })
		}
		r.mu.Unlock()
		return
	}
	activity = r.takeCommandOutputLocked(id, activity, output)
	r.mu.Unlock()
	r.emitActivity(activity)
}

// flushCommandOutput sends the output update that waited for the interval,
// unless the command ended meanwhile.
func (r *Runtime) flushCommandOutput(id string) {
	r.emitMu.Lock()
	defer r.emitMu.Unlock()
	r.mu.Lock()
	activity, running := r.active[id]
	output, ok := r.commandOutputs[id]
	if !running || !ok {
		r.mu.Unlock()
		return
	}
	activity = r.takeCommandOutputLocked(id, activity, output)
	r.mu.Unlock()
	r.emitActivity(activity)
}

// takeCommandOutputLocked puts the output so far in the command's activity
// and marks it sent.
func (r *Runtime) takeCommandOutputLocked(id string, activity Activity, output *runningOutput) Activity {
	if output.flush != nil {
		output.flush.Stop()
		output.flush = nil
	}
	output.sent = time.Now()
	activity.Detail = commandOutput(output.text)
	r.active[id] = activity
	return activity
}

// endCommandOutputLocked forgets a command's output when it ends.
func (r *Runtime) endCommandOutputLocked(id string) {
	if output, ok := r.commandOutputs[id]; ok {
		if output.flush != nil {
			output.flush.Stop()
		}
		delete(r.commandOutputs, id)
	}
}

func (r *Runtime) emitActivity(event Activity) {
	if r.callbacks.Activity != nil {
		r.callbacks.Activity(event)
	}
}

func (r *Runtime) trackActivity(event Activity) {
	r.emitMu.Lock()
	defer r.emitMu.Unlock()
	r.mu.Lock()
	if event.Status == "running" {
		r.active[event.ID] = event
	} else {
		delete(r.active, event.ID)
		r.endCommandOutputLocked(event.ID)
	}
	r.mu.Unlock()
	r.emitActivity(event)
}

func (r *Runtime) complete(status string, err error) {
	r.mu.Lock()
	if r.settled {
		r.mu.Unlock()
		return
	}
	r.settled = true
	r.endGoalsLocked()
	r.interruptPending = false
	r.endSteersLocked()
	r.endThreadStopsLocked()
	active := make([]Activity, 0, len(r.active))
	ids := make([]string, 0, len(r.active))
	for id := range r.active {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		active = append(active, r.active[id])
	}
	r.active = make(map[string]Activity)
	r.messageText = nil
	for id := range r.commandOutputs {
		r.endCommandOutputLocked(id)
	}
	r.mu.Unlock()

	terminal := normalizeStatus(status, true)
	r.emitMu.Lock()
	for _, event := range active {
		event.Status = terminal
		r.emitActivity(event)
	}
	r.emitMu.Unlock()
	if status == "failed" && err == nil {
		err = errors.New("codex turn failed")
	}
	if r.callbacks.Complete != nil {
		r.callbacks.Complete(Completion{Status: terminal, Err: err})
	}
}

func (r *Runtime) fail(err error) {
	if err == nil {
		return
	}
	r.complete("failed", err)
	if r.callbacks.Error != nil {
		r.callbacks.Error(err)
	}
}

type rpcMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func (r *Runtime) takeID() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nextID++
	return r.nextID
}

func (r *Runtime) writeRequest(id int64, method string, params any) error {
	return r.write(map[string]any{"id": id, "method": method, "params": params})
}

func (r *Runtime) writeNotification(method string, params any) error {
	message := map[string]any{"method": method}
	if params != nil {
		message["params"] = params
	}
	return r.write(message)
}

func clientVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok || info.Main.Version == "" || info.Main.Version == "(devel)" {
		return "devel"
	}
	return info.Main.Version
}

func (r *Runtime) write(message any) error {
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	encoded, err := json.Marshal(message)
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	_, err = r.stdin.Write(encoded)
	return err
}

func requestName(id json.RawMessage) string {
	switch string(id) {
	case "1":
		return "initialize"
	case "2":
		return "thread start/resume"
	case "3":
		return "turn/start"
	default:
		return "request"
	}
}

// sessionBusyError preserves the app-server error text while letting callers
// match providers.ErrSessionBusy via errors.Is.
type sessionBusyError struct {
	err error
}

func (e sessionBusyError) Error() string        { return e.err.Error() }
func (e sessionBusyError) Unwrap() error        { return e.err }
func (e sessionBusyError) Is(target error) bool { return target == providers.ErrSessionBusy }

// isResumeActiveWriterError reports whether a JSON-RPC error is Codex refusing
// thread/resume (request ID 2 with a Conversation) because another client holds
// the thread's write lock.
func isResumeActiveWriterError(id json.RawMessage, conversation, message string) bool {
	return conversation != "" &&
		strings.TrimSpace(string(id)) == "2" &&
		strings.Contains(strings.ToLower(message), "already has an active writer")
}
