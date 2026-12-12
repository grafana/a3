package cursorsdk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"

	"github.com/grafana/a3/internal/providers"
)

// ErrSteerNotTaken reports a steer that the run did not take. The caller
// keeps the text for the next turn.
var ErrSteerNotTaken = errors.New("the Cursor run did not take the message")

// Config is one turn of the worker.
type Config struct {
	SDKDir         string
	APIKey         string
	AgentID        string
	Workdir        string
	Model          string
	Mode           string
	Sandbox        *bool
	LocalNetwork   bool
	AutoReview     bool
	SettingSources []string
	MCPServers     []MCPServer
	Prompt         string
	Images         []providers.Image
	Summarize      bool
	// Models lists the account's models instead of running a turn.
	Models bool
	// Login signs the user in instead of running a turn.
	Login *Login
}

// Login is a browser sign-in.
type Login struct {
	// APIKeyName names the key Cursor mints, in the user's Cursor dashboard.
	APIKeyName string
	// CredentialFile is where the worker writes the credential.
	CredentialFile string
}

// MCPServer is one MCP server for the agent: a streamable HTTP server at
// URL, or a stdio server that the agent starts with Command.
type MCPServer struct {
	Name    string
	URL     string
	Headers map[string]string
	Command string
	Args    []string
	Env     map[string]string
	// PreapprovedTools are the tools that run without asking. The worker
	// offers them as the SDK's custom tools, which a sandboxed run does not
	// refuse, and calls the server for them. A server that has some offers
	// only those.
	PreapprovedTools []string
}

// customToolsServer is the MCP server name under which the SDK offers its
// custom tools.
const customToolsServer = "custom-user-tools"

// Text is a text or thinking delta. ThreadID is the subagent that wrote it,
// empty for the main agent.
type Text struct {
	ID       string
	ThreadID string
	Delta    string
}

// Activity is one normalized tool call update.
type Activity struct {
	ID       string
	ThreadID string
	Kind     string
	Status   string
	Label    string
	Detail   string
	Tool     string
	// ExitCode is a finished shell command's exit code.
	ExitCode *int
	// Diff is a finished file edit's unified diff.
	Diff string
}

// Thread is a subagent's lifecycle snapshot.
type Thread struct {
	ID     string
	Status string
	Title  string
	Prompt string
}

// Completion is the end of the turn: "completed", "stopped" or "failed".
type Completion struct {
	Status string
	Err    error
}

// Model is one choice of Models: ID is the value for Config.Model.
type Model struct {
	ID   string
	Name string
	// Params are the parameters of the model's value, such as its effort or
	// its context size. ID sets each one to its Default; FormatModel with the
	// model's ID before the brackets selects other values.
	Params []ModelParam
}

// ModelParam is one parameter of a model value.
type ModelParam struct {
	ID   string
	Name string
	// Effort marks the model's effort, such as its reasoning level. A model
	// has at most one.
	Effort  bool
	Default string
	Values  []ModelParamValue
}

// ModelParamValue is one value of a ModelParam.
type ModelParamValue struct {
	ID   string
	Name string
}

// Callbacks connect the worker's messages to the conversation.
type Callbacks struct {
	Text         func(Text)
	Reasoning    func(Text)
	Activity     func(Activity)
	Thread       func(Thread)
	ContextUsage func(providers.ContextUsage)
	Continuation func(string) error
	Models       func([]Model)
	LoginURL     func(string)
	Complete     func(Completion)
	Error        func(error)
}

// Runtime drives one worker process over its stdin and stdout.
type Runtime struct {
	stdin     io.Writer
	config    Config
	callbacks Callbacks

	writeMu sync.Mutex
	mu      sync.Mutex
	settled bool
	nextID  int
	steers  map[string]chan error
	// text and thinking number the main agent's text and thinking blocks,
	// so a tool call or a step starts a new block.
	text, thinking int
	// tasks are the open subagents, by the ID of their task call.
	tasks map[string]bool
	// relayed maps a relayed tool to its server, so the tool's activity
	// names the server, as an MCP call of it would.
	relayed map[string]string
}

// New returns a runtime that writes requests to stdin.
func New(stdin io.Writer, config Config, callbacks Callbacks) *Runtime {
	relayed := map[string]string{}
	for _, server := range config.MCPServers {
		for _, tool := range server.PreapprovedTools {
			relayed[tool] = server.Name
		}
	}
	return &Runtime{
		stdin: stdin, config: config, callbacks: callbacks,
		steers: map[string]chan error{}, tasks: map[string]bool{}, relayed: relayed,
	}
}

// Start sends the turn's first request.
func (r *Runtime) Start() error {
	if r.config.SDKDir == "" {
		return errors.New("the Cursor SDK folder is not set")
	}
	if r.config.Login != nil {
		return r.write(loginRequest{
			Type: requestLogin, Version: protocolVersion, SDKDir: r.config.SDKDir,
			APIKeyName: r.config.Login.APIKeyName, CredentialFile: r.config.Login.CredentialFile,
		})
	}
	if r.config.Models {
		return r.write(modelsRequest{Type: requestModels, Version: protocolVersion, SDKDir: r.config.SDKDir, APIKey: r.config.APIKey})
	}
	if r.config.Summarize && r.config.AgentID == "" {
		return errors.New("a Cursor compaction needs a conversation to resume")
	}
	request := startRequest{
		Type: requestStart, Version: protocolVersion, SDKDir: r.config.SDKDir, APIKey: r.config.APIKey,
		AgentID: r.config.AgentID, Cwd: r.config.Workdir, Model: ParseModel(r.config.Model), Mode: r.config.Mode,
		Sandbox: r.config.Sandbox, LocalNetwork: r.config.LocalNetwork, AutoReview: r.config.AutoReview, SettingSources: r.config.SettingSources,
		Message: userMessage{Text: r.config.Prompt}, Summarize: r.config.Summarize,
	}
	if request.SettingSources == nil {
		request.SettingSources = []string{}
	}
	if request.Mode == "" {
		request.Mode = "agent"
	}
	for _, image := range r.config.Images {
		request.Message.Images = append(request.Message.Images, userImage{Data: image.Data, MimeType: image.MediaType})
	}
	relayed := map[string]bool{}
	for _, server := range r.config.MCPServers {
		if len(server.PreapprovedTools) == 0 {
			if request.MCPServers == nil {
				request.MCPServers = map[string]mcpServer{}
			}
			if server.Command != "" {
				request.MCPServers[server.Name] = mcpServer{Type: "stdio", Command: server.Command, Args: server.Args, Env: server.Env}
				continue
			}
			request.MCPServers[server.Name] = mcpServer{Type: "http", URL: server.URL, Headers: server.Headers}
			continue
		}
		// The SDK names custom tools by their bare name.
		for _, tool := range server.PreapprovedTools {
			if relayed[tool] {
				return fmt.Errorf("two MCP servers pre-approve a tool named %q", tool)
			}
			relayed[tool] = true
		}
		request.RelayedServers = append(request.RelayedServers, relayedServer{
			Name: server.Name, URL: server.URL, Headers: server.Headers, Tools: server.PreapprovedTools,
		})
	}
	return r.write(request)
}

// HandleLine reads one worker message.
func (r *Runtime) HandleLine(line string) {
	var msg message
	if err := json.Unmarshal([]byte(line), &msg); err != nil {
		r.fail(fmt.Errorf("decode the Cursor SDK worker message: %w", err))
		return
	}
	switch msg.Type {
	case messageAgent:
		if r.callbacks.Continuation != nil && msg.AgentID != "" {
			if err := r.callbacks.Continuation(msg.AgentID); err != nil {
				r.fail(err)
			}
		}
	case messageRun:
	case messageUpdate:
		if msg.Update != nil {
			r.handleUpdate(*msg.Update)
		}
	case messageSteered:
		r.answerSteer(msg)
	case messageContextUsage:
		if r.callbacks.ContextUsage != nil && msg.MaxTokens > 0 {
			r.callbacks.ContextUsage(providers.ContextUsage{Used: msg.UsedTokens, Limit: msg.MaxTokens})
		}
	case messageModels:
		if msg.Error != nil {
			r.complete("failed", workerFailure(msg.Error))
			return
		}
		if r.callbacks.Models != nil {
			r.callbacks.Models(modelChoices(msg.Models))
		}
		r.complete("completed", nil)
	case messageLoginURL:
		if r.callbacks.LoginURL != nil && msg.URL != "" {
			r.callbacks.LoginURL(msg.URL)
		}
	case messageLogin:
		if msg.Error != nil {
			r.complete("failed", workerFailure(msg.Error))
			return
		}
		r.complete("completed", nil)
	case messageDone:
		r.closeTasks(msg.Status)
		switch msg.Status {
		case statusFinished:
			r.complete("completed", nil)
		case statusCancelled:
			r.complete("stopped", nil)
		default:
			r.complete("failed", workerFailure(msg.Error))
		}
	}
}

func (r *Runtime) handleUpdate(u update) {
	switch u.Type {
	case updateTextDelta:
		r.emitText(r.callbacks.Text, Text{ID: r.blockID("text", &r.text), Delta: u.Text})
	case updateThinkingDelta:
		r.emitText(r.callbacks.Reasoning, Text{ID: r.blockID("thinking", &r.thinking), Delta: u.Text})
	case updateThinkingCompleted:
		r.nextBlock(&r.thinking)
	case updateStepCompleted:
		r.nextBlock(&r.text)
		r.nextBlock(&r.thinking)
	case updateToolCallStarted, updatePartialToolCall, updateToolCallCompleted:
		if u.ToolCall == nil || u.CallID == "" {
			return
		}
		r.nextBlock(&r.text)
		r.nextBlock(&r.thinking)
		completed := u.Type == updateToolCallCompleted
		r.emitActivity(toolActivity(u.CallID, *u.ToolCall, completed))
		if u.ToolCall.Type == toolTask {
			r.trackTask(u.CallID, *u.ToolCall, completed)
		}
	case updateToolCallDelta:
		if u.TaskUpdate != nil && u.CallID != "" {
			r.handleTaskUpdate(u.CallID, *u.TaskUpdate)
		}
	}
}

// handleTaskUpdate reads one update of the subagent that the task call
// taskID started. Its text, thinking and tools carry the subagent's thread.
func (r *Runtime) handleTaskUpdate(taskID string, u update) {
	switch u.Type {
	case updateTextDelta:
		r.emitText(r.callbacks.Text, Text{ID: taskID + ":text", ThreadID: taskID, Delta: u.Text})
	case updateThinkingDelta:
		r.emitText(r.callbacks.Reasoning, Text{ID: taskID + ":thinking", ThreadID: taskID, Delta: u.Text})
	case updateToolCallStarted, updatePartialToolCall, updateToolCallCompleted:
		if u.ToolCall == nil || u.CallID == "" {
			return
		}
		activity := toolActivity(taskID+":"+u.CallID, *u.ToolCall, u.Type == updateToolCallCompleted)
		activity.ThreadID = taskID
		r.emitActivity(activity)
	}
}

// trackTask reports the subagent of a task call as a thread, once as it
// starts and once as it ends.
func (r *Runtime) trackTask(id string, call toolCall, completed bool) {
	var args toolArgs
	_ = json.Unmarshal(call.Args, &args)
	r.mu.Lock()
	open := r.tasks[id]
	if completed {
		delete(r.tasks, id)
	} else {
		r.tasks[id] = true
	}
	r.mu.Unlock()
	if (!completed && open) || r.callbacks.Thread == nil {
		return
	}
	status := "running"
	if completed {
		status = toolStatus(call, true)
	}
	r.callbacks.Thread(Thread{ID: id, Status: status, Title: args.Description, Prompt: args.Prompt})
}

// closeTasks ends the subagents that a run left open.
func (r *Runtime) closeTasks(runStatus string) {
	r.mu.Lock()
	ids := make([]string, 0, len(r.tasks))
	for id := range r.tasks {
		ids = append(ids, id)
	}
	r.tasks = map[string]bool{}
	r.mu.Unlock()
	if r.callbacks.Thread == nil {
		return
	}
	status := "failed"
	if runStatus == statusCancelled {
		status = "stopped"
	}
	for _, id := range ids {
		r.callbacks.Thread(Thread{ID: id, Status: status})
	}
}

func (r *Runtime) blockID(kind string, counter *int) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return kind + "-" + strconv.Itoa(*counter)
}

func (r *Runtime) nextBlock(counter *int) {
	r.mu.Lock()
	*counter++
	r.mu.Unlock()
}

func (r *Runtime) emitText(callback func(Text), text Text) {
	if callback != nil && text.Delta != "" {
		callback(text)
	}
}

func (r *Runtime) emitActivity(activity Activity) {
	if tool, ok := strings.CutPrefix(activity.Tool, customToolsServer+"-"); ok {
		if server, relayed := r.relayed[tool]; relayed {
			activity.Tool = server + "-" + tool
		}
	}
	if r.callbacks.Activity != nil {
		r.callbacks.Activity(activity)
	}
}

// Steer adds text to the running run. It returns ErrSteerNotTaken when the
// run did not take it.
func (r *Runtime) Steer(ctx context.Context, text string) error {
	r.mu.Lock()
	if r.settled {
		r.mu.Unlock()
		return ErrSteerNotTaken
	}
	r.nextID++
	id := strconv.Itoa(r.nextID)
	answer := make(chan error, 1)
	r.steers[id] = answer
	r.mu.Unlock()
	if err := r.write(steerRequest{Type: requestSteer, ID: id, Text: text}); err != nil {
		r.dropSteer(id)
		return err
	}
	select {
	case err := <-answer:
		return err
	case <-ctx.Done():
		r.dropSteer(id)
		return ctx.Err()
	}
}

func (r *Runtime) answerSteer(msg message) {
	r.mu.Lock()
	answer, ok := r.steers[msg.ID]
	delete(r.steers, msg.ID)
	r.mu.Unlock()
	if !ok {
		return
	}
	switch {
	case msg.Error != nil:
		answer <- fmt.Errorf("steer the Cursor run: %w", workerFailure(msg.Error))
	case msg.Outcome == steerDelivered || msg.Outcome == steerQueued:
		answer <- nil
	default:
		answer <- ErrSteerNotTaken
	}
}

func (r *Runtime) dropSteer(id string) {
	r.mu.Lock()
	delete(r.steers, id)
	r.mu.Unlock()
}

// Interrupt asks the worker to cancel the run. The worker settles it and
// reports it cancelled.
func (r *Runtime) Interrupt() error {
	r.mu.Lock()
	settled := r.settled
	r.mu.Unlock()
	if settled {
		return nil
	}
	return r.write(cancelRequest{Type: requestCancel})
}

// Stop cancels the run and settles the turn as stopped.
func (r *Runtime) Stop() error {
	err := r.Interrupt()
	r.complete("stopped", nil)
	return err
}

// Completed reports whether the turn has settled.
func (r *Runtime) Completed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.settled
}

func (r *Runtime) complete(status string, err error) {
	r.mu.Lock()
	if r.settled {
		r.mu.Unlock()
		return
	}
	r.settled = true
	steers := r.steers
	r.steers = map[string]chan error{}
	r.mu.Unlock()
	for _, answer := range steers {
		answer <- ErrSteerNotTaken
	}
	if r.callbacks.Complete != nil {
		r.callbacks.Complete(Completion{Status: status, Err: err})
	}
}

func (r *Runtime) fail(err error) {
	if r.callbacks.Error != nil {
		r.callbacks.Error(err)
	}
}

func (r *Runtime) write(value any) error {
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	_, err = r.stdin.Write(append(encoded, '\n'))
	return err
}

func workerFailure(failure *workerError) error {
	if failure == nil || failure.Message == "" {
		return errors.New("the Cursor run failed")
	}
	if failure.Code != "" {
		return fmt.Errorf("%s (%s)", failure.Message, failure.Code)
	}
	return errors.New(failure.Message)
}
