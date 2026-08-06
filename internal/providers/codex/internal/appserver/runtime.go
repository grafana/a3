// Package codexapp owns the private Codex app-server JSON-RPC protocol used by
// a3's provider-neutral process API.
package codexapp

import (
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
	ExtraRoots   []string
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
	Interaction  func(Interaction)
	Conversation func(string) error
	Complete     func(Completion)
	Error        func(error)
}

// Runtime manages one initialized app-server connection and one turn.
type Runtime struct {
	connection *rpcConnection
	config     Config
	callbacks  Callbacks

	activityMu       sync.Mutex
	mu               sync.Mutex
	threadID         string
	turnID           string
	active           map[string]Activity
	threads          map[string]Thread
	serverRequests   map[string]serverRequestLifecycle
	settled          bool
	interruptPending bool
}

// New creates a Codex app-server runtime over stdin.
func New(stdin io.Writer, config Config, callbacks Callbacks) *Runtime {
	config.ExtraRoots = append([]string(nil), config.ExtraRoots...)
	runtime := &Runtime{
		config:         config,
		callbacks:      callbacks,
		active:         make(map[string]Activity),
		threads:        make(map[string]Thread),
		serverRequests: make(map[string]serverRequestLifecycle),
	}
	runtime.connection = newRPCConnection(stdin, rpcConnectionCallbacks{
		Notification: runtime.handleNotification,
		Request:      runtime.handleInteractionRequest,
		Error:        runtime.fail,
	})
	return runtime
}

// Start begins the mandatory initialize handshake.
func (r *Runtime) Start() error {
	if err := validateSandbox(r.config.Sandbox); err != nil {
		return err
	}
	_, err := r.connection.request("initialize", map[string]any{
		"clientInfo": map[string]any{
			"name":    "a3",
			"title":   "a3",
			"version": clientVersion(),
		},
		"capabilities": map[string]any{"experimentalApi": true},
	}, r.handleInitializeResponse)
	return err
}

// HandleLine consumes one app-server JSONL record.
func (r *Runtime) HandleLine(line string) {
	r.connection.handleLine(line)
}

// Interrupt asks app-server to stop the active turn. If the handshake has not
// produced a turn yet, one interrupt is queued until the turn starts.
func (r *Runtime) Interrupt() error {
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
	_, err := r.connection.request("turn/interrupt", map[string]any{
		"threadId": r.threadID,
		"turnId":   r.turnID,
	}, func(response rpcResponse) error {
		return rpcResponseError(response)
	})
	return err
}

// Stop interrupts the active turn when possible and terminalizes every open
// activity as stopped in deterministic ID order.
func (r *Runtime) Stop() error {
	err := r.Interrupt()
	r.complete("stopped", nil)
	return err
}

// Completed reports whether a terminal turn notification was received.
func (r *Runtime) Completed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.settled
}

func (r *Runtime) handleInitializeResponse(response rpcResponse) error {
	if err := rpcResponseError(response); err != nil {
		return err
	}
	if err := r.connection.notify("initialized", nil); err != nil {
		return err
	}
	if len(r.config.ExtraRoots) > 0 {
		_, err := r.connection.request("skills/extraRoots/set", map[string]any{
			"extraRoots": r.config.ExtraRoots,
		}, r.handleExtraRootsResponse)
		return err
	}
	return r.startThread()
}

func (r *Runtime) handleExtraRootsResponse(response rpcResponse) error {
	if err := rpcResponseError(response); err != nil {
		return err
	}
	return r.startThread()
}

func (r *Runtime) startThread() error {
	method := "thread/start"
	params := map[string]any{"approvalPolicy": "on-request"}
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
	_, err := r.connection.request(method, params, r.handleThreadResponse)
	return err
}

func (r *Runtime) handleThreadResponse(response rpcResponse) error {
	if err := rpcResponseError(response); err != nil {
		return err
	}
	var result struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if err := json.Unmarshal(response.Result, &result); err != nil || result.Thread.ID == "" {
		return errors.New("decode codex thread response: missing thread id")
	}
	r.mu.Lock()
	r.threadID = result.Thread.ID
	r.mu.Unlock()
	if r.callbacks.Conversation != nil {
		if err := r.callbacks.Conversation(result.Thread.ID); err != nil {
			return fmt.Errorf("capture codex conversation: %w", err)
		}
	}
	params := map[string]any{
		"threadId": result.Thread.ID,
		"input": []any{map[string]any{
			"type": "text",
			"text": r.config.Prompt,
		}},
	}
	if r.config.Model != "" {
		params["model"] = r.config.Model
	}
	_, err := r.connection.request("turn/start", params, r.handleTurnResponse)
	return err
}

func (r *Runtime) handleTurnResponse(response rpcResponse) error {
	if err := rpcResponseError(response); err != nil {
		return err
	}
	var result struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	if err := json.Unmarshal(response.Result, &result); err != nil || result.Turn.ID == "" {
		return errors.New("decode codex turn response: missing turn id")
	}
	r.mu.Lock()
	r.turnID = result.Turn.ID
	interrupt := r.interruptPending && !r.settled
	r.interruptPending = false
	var interruptErr error
	if interrupt {
		interruptErr = r.writeInterruptLocked()
	}
	r.mu.Unlock()
	if interruptErr != nil {
		return fmt.Errorf("write codex turn/interrupt: %w", interruptErr)
	}
	return nil
}

func rpcResponseError(response rpcResponse) error {
	if response.Error == nil {
		return nil
	}
	if response.Error.Code == 0 {
		return errors.New(response.Error.Message)
	}
	return fmt.Errorf("JSON-RPC error %d: %s", response.Error.Code, response.Error.Message)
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
		r.mu.Lock()
		rootThreadID := r.threadID
		capturedRoot := rootThreadID == ""
		if capturedRoot {
			r.threadID = event.Thread.ID
		}
		r.mu.Unlock()
		if rootThreadID != "" && event.Thread.ID != rootThreadID {
			r.ensureThread(event.Thread.ID, "", "running")
			return
		}
		if capturedRoot && r.callbacks.Conversation != nil {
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
		activities := normalizeItemActivities(event.Item, method == "item/completed")
		if len(activities) == 0 {
			return
		}
		r.announceThread(event.ThreadID)
		for _, activity := range activities {
			activity.ThreadID = r.publicThreadID(event.ThreadID)
			r.trackActivity(activity)
		}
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
		rootThreadID := r.rootThreadID()
		if rootThreadID != "" && event.ThreadID != "" && event.ThreadID != rootThreadID {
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
	Content           []struct {
		Type string `json:"type"`
		Name string `json:"name"`
		Path string `json:"path"`
	} `json:"content"`
	AgentsStates map[string]struct {
		Status string `json:"status"`
	} `json:"agentsStates"`
	Changes []struct {
		Path string `json:"path"`
	} `json:"changes"`
}

func (r *Runtime) publicThreadID(id string) string {
	rootThreadID := r.rootThreadID()
	if id == "" || id == rootThreadID {
		return ""
	}
	return id
}

func (r *Runtime) rootThreadID() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.threadID
}

func (r *Runtime) ensureThread(id, parentID, status string) {
	r.mu.Lock()
	rootThreadID := r.threadID
	id = publicThreadIDForRoot(id, rootThreadID)
	if id == "" {
		r.mu.Unlock()
		return
	}
	parentID = publicThreadIDForRoot(parentID, rootThreadID)
	if status == "" {
		status = "running"
	}
	next := Thread{ID: id, ParentID: parentID, Status: status}
	if previous, ok := r.threads[id]; ok {
		if next.ParentID == "" {
			next.ParentID = previous.ParentID
		}
		if previous == next {
			r.mu.Unlock()
			return
		}
	}
	r.threads[id] = next
	r.mu.Unlock()
	if r.callbacks.Thread != nil {
		r.callbacks.Thread(next)
	}
}

func (r *Runtime) announceThread(id string) {
	r.mu.Lock()
	id = publicThreadIDForRoot(id, r.threadID)
	if id == "" {
		r.mu.Unlock()
		return
	}
	if _, ok := r.threads[id]; ok {
		r.mu.Unlock()
		return
	}
	next := Thread{ID: id, Status: "running"}
	r.threads[id] = next
	r.mu.Unlock()
	if r.callbacks.Thread != nil {
		r.callbacks.Thread(next)
	}
}

func publicThreadIDForRoot(id, rootThreadID string) string {
	if id == "" || id == rootThreadID {
		return ""
	}
	return id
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

func normalizeItemActivities(value item, completed bool) []Activity {
	activities := []Activity{}
	if value.Type == "userMessage" {
		for i, input := range value.Content {
			if input.Type != "skill" {
				continue
			}
			label := input.Name
			if label == "" {
				label = "skill"
			}
			activities = append(activities, Activity{
				ID:     fmt.Sprintf("%s:skill:%d", value.ID, i),
				Kind:   "skill",
				Status: normalizeStatus(value.Status, completed),
				Label:  label,
				Detail: providers.BoundedActivityDetail(input.Path),
			})
		}
		return activities
	}

	activity, ok := normalizeItem(value, completed)
	if !ok {
		return activities
	}
	return append(activities, activity)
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
	event.Detail = providers.BoundedActivityDetail(event.Detail)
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
	r.activityMu.Lock()
	defer r.activityMu.Unlock()

	r.mu.Lock()
	if r.settled {
		r.mu.Unlock()
		return
	}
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
	r.activityMu.Lock()
	r.mu.Lock()
	if r.settled {
		r.mu.Unlock()
		r.activityMu.Unlock()
		return
	}
	r.settled = true
	r.interruptPending = false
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

	terminal := normalizeStatus(status, true)
	for _, event := range active {
		event.Status = terminal
		if r.callbacks.Activity != nil {
			r.callbacks.Activity(event)
		}
	}
	r.activityMu.Unlock()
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

func clientVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok || info.Main.Version == "" || info.Main.Version == "(devel)" {
		return "devel"
	}
	return info.Main.Version
}
