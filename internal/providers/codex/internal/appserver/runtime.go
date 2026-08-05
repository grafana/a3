// Package codexapp owns the private Codex app-server JSON-RPC protocol used by
// a3's provider-neutral process API.
package codexapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime/debug"
	"sort"
	"strings"
	"sync"

	"github.com/grafana/a3/internal/providers"
)

// Config contains the provider-neutral values needed to start one Codex turn.
type Config struct {
	Prompt       string
	Workdir      string
	Conversation string
	Model        string
	Sandbox      string
	Interactions bool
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
}

// Thread is an internal child-thread lifecycle snapshot.
type Thread struct {
	ID       string
	ParentID string
	Status   string
}

// Completion describes the terminal Codex turn state.
type Completion struct {
	Status string
	Err    error
}

// Callbacks connect protocol events to a3 process capture.
type Callbacks struct {
	Thread       func(Thread)
	Text         func(Text)
	Activity     func(Activity)
	Conversation func(string) error
	Complete     func(Completion)
	Error        func(error)
	Interaction  func(providers.Interaction) providers.InteractionHandle
}

// Runtime manages one initialized app-server connection and one turn.
type Runtime struct {
	stdin       io.Writer
	stdinCloser io.Closer
	config      Config
	callbacks   Callbacks

	writeMu          sync.Mutex
	closeOnce        sync.Once
	closeErr         error
	mu               sync.Mutex
	nextID           int64
	threadID         string
	turnID           string
	active           map[string]Activity
	threads          map[string]Thread
	settled          bool
	interruptPending bool
	requests         map[string]*serverRequest
}

// New creates a Codex app-server runtime over stdin.
func New(stdin io.Writer, config Config, callbacks Callbacks) *Runtime {
	runtime := &Runtime{
		stdin:     stdin,
		config:    config,
		callbacks: callbacks,
		nextID:    3,
		active:    make(map[string]Activity),
		threads:   make(map[string]Thread),
		requests:  make(map[string]*serverRequest),
	}
	runtime.stdinCloser, _ = stdin.(io.Closer)
	return runtime
}

// Start begins the mandatory initialize handshake.
func (r *Runtime) Start() error {
	if err := validateSandbox(r.config.Sandbox); err != nil {
		return err
	}
	return r.writeRequest(1, "initialize", map[string]any{
		"clientInfo": map[string]any{
			"name":    "a3",
			"title":   "a3",
			"version": clientVersion(),
		},
		"capabilities": map[string]any{"experimentalApi": true},
	})
}

// HandleLine consumes one app-server JSONL record.
func (r *Runtime) HandleLine(line string) {
	var message rpcMessage
	if err := json.Unmarshal([]byte(line), &message); err != nil {
		r.fail(fmt.Errorf("decode codex app-server JSON-RPC: %w", err))
		return
	}
	if message.Error != nil {
		r.fail(fmt.Errorf("codex app-server %s: %s", requestName(message.ID), message.Error.Message))
		return
	}
	if message.Method != "" {
		if hasRPCID(message.ID) {
			r.handleServerRequest(message.ID, message.Method, message.Params)
			return
		}
		r.handleNotification(message.Method, message.Params)
		return
	}
	if hasRPCID(message.ID) {
		r.handleResponse(message.ID, message.Result)
	}
}

func hasRPCID(id json.RawMessage) bool {
	value := strings.TrimSpace(string(id))
	return value != "" && value != "null"
}

// Interrupt asks app-server to stop the active turn. If the handshake has not
// produced a turn yet, one interrupt is queued until the turn starts.
func (r *Runtime) Interrupt() error {
	return r.InterruptContext(context.Background())
}

// InterruptContext asks app-server to stop the active turn and bounds a
// potentially blocked protocol write by ctx.
func (r *Runtime) InterruptContext(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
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
	return r.writeInterruptLocked(ctx)
}

func (r *Runtime) writeInterruptLocked(ctx context.Context) error {
	r.nextID++
	return r.writeRequestContext(ctx, r.nextID, "turn/interrupt", map[string]any{
		"threadId": r.threadID,
		"turnId":   r.turnID,
	})
}

// Stop interrupts the active turn when possible and terminalizes every open
// activity as stopped in deterministic ID order.
func (r *Runtime) Stop() error {
	return r.StopContext(context.Background())
}

// StopContext interrupts and settles the active turn, bounding the interrupt
// write by ctx.
func (r *Runtime) StopContext(ctx context.Context) error {
	err := r.InterruptContext(ctx)
	r.complete("stopped", nil)
	return err
}

// Completed reports whether a terminal turn notification was received.
func (r *Runtime) Completed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.settled
}

func (r *Runtime) handleResponse(id json.RawMessage, result json.RawMessage) {
	switch string(id) {
	case "1":
		if err := r.writeNotification("initialized", nil); err != nil {
			r.fail(fmt.Errorf("write codex initialized: %w", err))
			return
		}
		method := "thread/start"
		approvalPolicy := "never"
		if r.config.Interactions {
			approvalPolicy = "on-request"
		}
		params := map[string]any{"approvalPolicy": approvalPolicy}
		if r.config.Workdir != "" {
			params["cwd"] = r.config.Workdir
		}
		if r.config.Sandbox != "" {
			params["sandbox"] = r.config.Sandbox
		}
		if r.config.Conversation != "" {
			method = "thread/resume"
			params["threadId"] = r.config.Conversation
		}
		if err := r.writeRequest(2, method, params); err != nil {
			r.fail(fmt.Errorf("write codex %s: %w", method, err))
		}
	case "2":
		var response struct {
			Thread struct {
				ID string `json:"id"`
			} `json:"thread"`
		}
		if err := json.Unmarshal(result, &response); err != nil || response.Thread.ID == "" {
			r.fail(errors.New("decode codex thread response: missing thread id"))
			return
		}
		r.mu.Lock()
		r.threadID = response.Thread.ID
		r.mu.Unlock()
		if r.callbacks.Conversation != nil {
			if err := r.callbacks.Conversation(response.Thread.ID); err != nil {
				r.fail(fmt.Errorf("capture codex conversation: %w", err))
				return
			}
		}
		params := map[string]any{
			"threadId": response.Thread.ID,
			"input": []any{map[string]any{
				"type": "text",
				"text": r.config.Prompt,
			}},
		}
		if r.config.Model != "" {
			params["model"] = r.config.Model
		}
		if err := r.writeRequest(3, "turn/start", params); err != nil {
			r.fail(fmt.Errorf("write codex turn/start: %w", err))
		}
	case "3":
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
		interrupt := r.interruptPending && !r.settled
		r.interruptPending = false
		var interruptErr error
		if interrupt {
			interruptErr = r.writeInterruptLocked(context.Background())
		}
		r.mu.Unlock()
		if interruptErr != nil {
			r.fail(fmt.Errorf("write codex turn/interrupt: %w", interruptErr))
		}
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
	case "item/agentMessage/delta":
		var event struct {
			ThreadID string `json:"threadId"`
			ItemID   string `json:"itemId"`
			Delta    string `json:"delta"`
		}
		if json.Unmarshal(params, &event) == nil && event.Delta != "" {
			r.announceThread(event.ThreadID)
			if r.callbacks.Text != nil {
				r.callbacks.Text(Text{ID: event.ItemID, ThreadID: r.publicThreadID(event.ThreadID), Delta: event.Delta})
			}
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
		if r.callbacks.Conversation != nil {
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
		activity, ok := normalizeItem(event.Item, method == "item/completed")
		if !ok {
			return
		}
		r.announceThread(event.ThreadID)
		activity.ThreadID = r.publicThreadID(event.ThreadID)
		r.trackActivity(activity)
	case "serverRequest/resolved":
		r.resolveServerRequest(params)
	case "turn/completed":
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

type item struct {
	ID                string   `json:"id"`
	Type              string   `json:"type"`
	Status            string   `json:"status"`
	Text              string   `json:"text"`
	Command           string   `json:"command"`
	Cwd               string   `json:"cwd"`
	Server            string   `json:"server"`
	Tool              string   `json:"tool"`
	Prompt            string   `json:"prompt"`
	Query             string   `json:"query"`
	Path              string   `json:"path"`
	Result            string   `json:"result"`
	DurationMS        int64    `json:"durationMs"`
	SenderThreadID    string   `json:"senderThreadId"`
	ReceiverThreadIDs []string `json:"receiverThreadIds"`
	AgentThreadID     string   `json:"agentThreadId"`
	AgentKind         string   `json:"kind"`
	AgentsStates      map[string]struct {
		Status string `json:"status"`
	} `json:"agentsStates"`
	Changes []struct {
		Path string `json:"path"`
	} `json:"changes"`
}

func (r *Runtime) publicThreadID(id string) string {
	if id == "" || id == r.threadID {
		return ""
	}
	return id
}

func (r *Runtime) ensureThread(id, parentID, status string) {
	id = r.publicThreadID(id)
	if id == "" {
		return
	}
	parentID = r.publicThreadID(parentID)
	if status == "" {
		status = "running"
	}
	next := Thread{ID: id, ParentID: parentID, Status: status}
	if previous, ok := r.threads[id]; ok {
		if next.ParentID == "" {
			next.ParentID = previous.ParentID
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
		r.ensureThread(value.AgentThreadID, "", normalizeSubAgentActivity(value.AgentKind))
	}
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

func normalizeSubAgentActivity(kind string) string {
	if kind == "interrupted" {
		return "stopped"
	}
	return "running"
}

func normalizeItem(value item, completed bool) (Activity, bool) {
	event := Activity{ID: value.ID, Status: normalizeStatus(value.Status, completed)}
	switch value.Type {
	case "reasoning":
		event.Kind, event.Label = "reasoning", "Reasoning"
	case "plan":
		event.Kind, event.Label = "plan", value.Text
	case "commandExecution":
		event.Kind, event.Label, event.Detail = "command", value.Command, value.Cwd
	case "fileChange":
		event.Kind = "file-change"
		paths := make([]string, 0, len(value.Changes))
		for _, change := range value.Changes {
			paths = append(paths, change.Path)
		}
		event.Label = strings.Join(paths, ", ")
	case "mcpToolCall":
		event.Kind, event.Label = "tool", strings.TrimPrefix(value.Server+"/"+value.Tool, "/")
	case "dynamicToolCall":
		event.Kind, event.Label = "tool", value.Tool
	case "collabAgentToolCall", "subAgentActivity":
		event.Kind, event.Label, event.Detail = "delegated-agent", value.Tool, value.Prompt
	case "webSearch":
		event.Kind, event.Label = "web-search", value.Query
	case "imageView":
		event.Kind, event.Label = "image", value.Path
	case "imageGeneration":
		event.Kind, event.Label = "image", value.Result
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

func (r *Runtime) trackActivity(event Activity) {
	r.mu.Lock()
	if event.Status == "running" {
		r.active[event.ID] = event
	} else {
		delete(r.active, event.ID)
	}
	r.mu.Unlock()
	if r.callbacks.Activity != nil {
		r.callbacks.Activity(event)
	}
}

func (r *Runtime) complete(status string, err error) {
	if status == "failed" && err == nil {
		err = errors.New("codex turn failed")
	}
	r.mu.Lock()
	if r.settled {
		r.mu.Unlock()
		return
	}
	r.settled = true
	r.interruptPending = false
	requests := make([]*serverRequest, 0, len(r.requests))
	for _, request := range r.requests {
		requests = append(requests, request)
	}
	r.requests = make(map[string]*serverRequest)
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
	r.mu.Unlock()
	for _, request := range requests {
		if err != nil {
			request.fail(err)
		} else {
			request.cancel()
		}
	}

	terminal := normalizeStatus(status, true)
	for _, event := range active {
		event.Status = terminal
		if r.callbacks.Activity != nil {
			r.callbacks.Activity(event)
		}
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

func (r *Runtime) writeRequestContext(ctx context.Context, id int64, method string, params any) error {
	return r.writeContext(ctx, map[string]any{"id": id, "method": method, "params": params})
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

func (r *Runtime) writeContext(ctx context.Context, message any) error {
	if r.stdinCloser == nil {
		return r.write(message)
	}
	return providers.RunCancellableWrite(ctx, r.closeStdin, func() error {
		return r.write(message)
	})
}

func (r *Runtime) closeStdin() error {
	r.closeOnce.Do(func() {
		r.closeErr = r.stdinCloser.Close()
	})
	return r.closeErr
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
