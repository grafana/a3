package pi

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
)

// ErrInputClosed reports a write after the Pi RPC input has begun closing.
var ErrInputClosed = errors.New("pi rpc input is closed")

// ErrGetCommandsUnsupported reports an older Pi RPC runtime without the
// structured get_commands feature.
var ErrGetCommandsUnsupported = errors.New("pi rpc get_commands is unsupported")

var (
	ErrInteractionResponded       = errors.New("interaction already responded")
	ErrInvalidInteractionResponse = errors.New("invalid interaction response")
)

// Command is one structured Pi RPC command descriptor.
type Command struct {
	Name        string
	Description string
	Source      string
	Location    string
	Path        string
}

type commandResult struct {
	commands []Command
	err      error
}

type Choice struct {
	ID          string
	Label       string
	Description string
}

type Response struct {
	ChoiceIDs []string
	Text      string
	Cancel    bool
}

type Interaction struct {
	ID        string
	ThreadID  string
	Kind      string
	Title     string
	Prompt    string
	Choices   []Choice
	AllowText bool
	Multiple  bool
	Secret    bool
	Canceled  <-chan struct{}
	Respond   func(context.Context, Response) error
}

// RuntimeCallbacks project Pi RPC state into root orchestration.
type RuntimeCallbacks struct {
	Text         func(string)
	Interaction  func(Interaction)
	Continuation func(string) error
	Error        func(error)
	Stderr       func(string)
}

// Runtime manages one Pi JSONL RPC session.
type Runtime struct {
	stdin              io.WriteCloser
	emitText           func(string)
	emitInteraction    func(Interaction)
	updateConversation func(string) error
	setError           func(error)
	emitStderr         func(string)

	writeMu sync.Mutex
	mu      sync.Mutex
	nextID  uint64

	active                    bool
	pendingPromptResponses    int
	settledWhilePromptPending bool
	closing                   bool
	stateRequested            bool
	stateRequestID            string
	stdinClosed               bool
	completed                 bool
	failed                    error
	failureRecorded           chan struct{}
	pendingAborts             []string
	pendingCommandRequests    map[string]chan commandResult
}

// NewRuntime creates a managed Pi JSONL RPC runtime over stdin.
func NewRuntime(stdin io.WriteCloser, callbacks RuntimeCallbacks) *Runtime {
	if callbacks.Text == nil {
		callbacks.Text = func(string) {}
	}
	if callbacks.Continuation == nil {
		callbacks.Continuation = func(string) error { return nil }
	}
	if callbacks.Error == nil {
		callbacks.Error = func(error) {}
	}
	if callbacks.Stderr == nil {
		callbacks.Stderr = func(string) {}
	}
	return &Runtime{
		stdin:                  stdin,
		emitText:               callbacks.Text,
		emitInteraction:        callbacks.Interaction,
		updateConversation:     callbacks.Continuation,
		setError:               callbacks.Error,
		emitStderr:             callbacks.Stderr,
		failureRecorded:        make(chan struct{}),
		pendingCommandRequests: make(map[string]chan commandResult),
	}
}

// GetCommands requests Pi's authoritative structured command registry.
func (p *Runtime) GetCommands(ctx context.Context) ([]Command, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}

	p.mu.Lock()
	if p.failed != nil {
		err := p.failed
		p.mu.Unlock()
		return nil, err
	}
	if p.closing || p.stdinClosed {
		p.mu.Unlock()
		return nil, ErrInputClosed
	}
	id := p.nextRequestIDLocked()
	result := make(chan commandResult, 1)
	p.pendingCommandRequests[id] = result
	p.mu.Unlock()

	command := struct {
		ID   string `json:"id"`
		Type string `json:"type"`
	}{ID: id, Type: "get_commands"}
	if err := p.writeJSON(command); err != nil {
		p.removeCommandRequest(id)
		err = fmt.Errorf("write pi rpc get_commands: %w", err)
		p.fail(err)
		return nil, err
	}

	select {
	case got := <-result:
		return got.commands, got.err
	case <-ctx.Done():
		p.removeCommandRequest(id)
		return nil, ctx.Err()
	}
}

// End reports that no more structured RPC responses can arrive. A pending
// command request must be failed here because process waiting starts only after
// startup registry verification has completed.
func (p *Runtime) End(err error) {
	p.mu.Lock()
	hasPendingCommands := len(p.pendingCommandRequests) > 0 && p.failed == nil
	p.mu.Unlock()
	if !hasPendingCommands {
		return
	}
	if err == nil {
		err = io.EOF
	}
	p.fail(fmt.Errorf("pi rpc stream ended: %w", err))
}

func (p *Runtime) Send(ctx context.Context, text string) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}

	p.mu.Lock()
	if p.failed != nil {
		err := p.failed
		p.mu.Unlock()
		return err
	}
	if p.closing || p.stdinClosed {
		p.mu.Unlock()
		return ErrInputClosed
	}
	id := p.nextRequestIDLocked()
	p.active = true
	p.pendingPromptResponses++
	p.mu.Unlock()

	command := struct {
		ID                string `json:"id"`
		Type              string `json:"type"`
		Message           string `json:"message"`
		StreamingBehavior string `json:"streamingBehavior"`
	}{
		ID:                id,
		Type:              "prompt",
		Message:           text,
		StreamingBehavior: "steer",
	}
	if err := p.writeJSON(command); err != nil {
		p.fail(fmt.Errorf("write pi rpc prompt: %w", err))
		return err
	}
	return nil
}

func (p *Runtime) Abort(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}

	p.mu.Lock()
	if p.failed != nil {
		err := p.failed
		p.mu.Unlock()
		return err
	}
	if p.stdinClosed {
		p.mu.Unlock()
		return ErrInputClosed
	}
	id := p.nextRequestIDLocked()
	p.pendingAborts = append(p.pendingAborts, id)
	p.mu.Unlock()

	command := struct {
		ID   string `json:"id"`
		Type string `json:"type"`
	}{ID: id, Type: "abort"}
	if err := p.writeJSON(command); err != nil {
		p.finishAbort(id)
		p.fail(fmt.Errorf("write pi rpc abort: %w", err))
		return err
	}
	return nil
}

// FinishInput requests final session state once active work settles.
func (p *Runtime) FinishInput() error {
	p.mu.Lock()
	if p.failed != nil {
		err := p.failed
		p.mu.Unlock()
		return err
	}
	if p.closing {
		p.mu.Unlock()
		return nil
	}
	p.closing = true
	active := p.active || p.pendingPromptResponses > 0
	p.mu.Unlock()
	if active {
		return nil
	}
	if err := p.requestState(); err != nil {
		err = fmt.Errorf("request pi rpc state: %w", err)
		p.fail(err)
		return err
	}
	return nil
}

func (p *Runtime) Read(input io.Reader) {
	reader := bufio.NewReader(input)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			switch {
			case errors.Is(err, io.EOF) && line == "":
				return
			case errors.Is(err, io.EOF):
				p.fail(errors.New("read pi rpc stdout: unterminated JSONL record"))
			default:
				p.fail(fmt.Errorf("read pi rpc stdout: %w", err))
			}
			return
		}
		line = strings.TrimSuffix(line, "\n")
		p.HandleLine(strings.TrimSuffix(line, "\r"))
	}
}

func (p *Runtime) HandleLine(line string) {
	var envelope struct {
		Type    string          `json:"type"`
		ID      string          `json:"id"`
		Command string          `json:"command"`
		Success *bool           `json:"success"`
		Error   string          `json:"error"`
		Data    json.RawMessage `json:"data"`
		Method  string          `json:"method"`
		Message json.RawMessage `json:"message"`
	}
	if err := json.Unmarshal([]byte(line), &envelope); err != nil {
		p.fail(fmt.Errorf("decode pi rpc line: %w", err))
		return
	}

	switch envelope.Type {
	case "response":
		p.handleResponse(envelope.ID, envelope.Command, envelope.Success, envelope.Error, envelope.Data)
	case "agent_settled":
		p.handleSettled()
	case "message_end":
		p.handleMessage(envelope.Message)
	case "extension_ui_request":
		p.handleUIRequest([]byte(line))
	}
}

func (p *Runtime) handleResponse(id, command string, success *bool, errorMessage string, data json.RawMessage) {
	if command == "get_commands" {
		p.handleCommandsResponse(id, success, errorMessage, data)
		return
	}
	if command == "abort" {
		p.finishAbort(id)
	}
	if success == nil {
		p.fail(errors.New("decode pi rpc response: missing success"))
		return
	}

	p.mu.Lock()
	requestState := false
	if command == "prompt" && p.pendingPromptResponses > 0 {
		p.pendingPromptResponses--
		if p.pendingPromptResponses == 0 && p.closing && p.settledWhilePromptPending {
			p.settledWhilePromptPending = false
			p.active = false
			requestState = true
		}
	}
	isStateResponse := command == "get_state" && p.stateRequested && id == p.stateRequestID
	p.mu.Unlock()

	if !*success {
		if errorMessage == "" {
			errorMessage = "command failed"
		}
		p.fail(fmt.Errorf("pi rpc %s: %s", command, errorMessage))
		return
	}
	if requestState {
		if err := p.requestState(); err != nil {
			p.fail(fmt.Errorf("request pi rpc state: %w", err))
		}
		return
	}
	if !isStateResponse {
		return
	}

	var state struct {
		SessionID           string `json:"sessionId"`
		IsStreaming         bool   `json:"isStreaming"`
		PendingMessageCount int    `json:"pendingMessageCount"`
	}
	if err := json.Unmarshal(data, &state); err != nil {
		p.fail(fmt.Errorf("decode pi rpc state: %w", err))
		return
	}

	p.mu.Lock()
	busy := state.IsStreaming || state.PendingMessageCount > 0 || p.active || p.pendingPromptResponses > 0
	if busy {
		p.stateRequested = false
		p.active = true
	}
	p.mu.Unlock()
	if busy {
		return
	}

	if state.SessionID != "" {
		if err := p.updateConversation(state.SessionID); err != nil {
			p.fail(fmt.Errorf("update pi conversation: %w", err))
			return
		}
	}
	if err := p.closeStdin(); err != nil {
		p.fail(fmt.Errorf("close pi rpc stdin: %w", err))
		return
	}
	p.mu.Lock()
	p.completed = true
	p.mu.Unlock()
}

func (p *Runtime) handleCommandsResponse(
	id string,
	success *bool,
	errorMessage string,
	data json.RawMessage,
) {
	result := p.takeCommandRequest(id)
	if result == nil {
		return
	}
	if success == nil {
		result <- commandResult{err: errors.New("decode pi rpc get_commands response: missing success")}
		return
	}
	if !*success {
		if errorMessage == "" {
			errorMessage = "command failed"
		}
		err := fmt.Errorf("pi rpc get_commands: %s", errorMessage)
		lower := strings.ToLower(errorMessage)
		if strings.Contains(lower, "unknown") || strings.Contains(lower, "unsupported") || strings.Contains(lower, "not found") {
			err = fmt.Errorf("%w: %s", ErrGetCommandsUnsupported, errorMessage)
		}
		result <- commandResult{err: err}
		return
	}

	var native struct {
		Commands *[]struct {
			Name        *string `json:"name"`
			Description string  `json:"description"`
			Source      *string `json:"source"`
			Location    string  `json:"location"`
			Path        string  `json:"path"`
		} `json:"commands"`
	}
	if err := json.Unmarshal(data, &native); err != nil || native.Commands == nil {
		if err != nil {
			result <- commandResult{err: fmt.Errorf("decode pi rpc get_commands response: %w", err)}
		} else {
			result <- commandResult{err: errors.New("decode pi rpc get_commands response: missing commands")}
		}
		return
	}
	commands := make([]Command, 0, len(*native.Commands))
	for index, command := range *native.Commands {
		if command.Name == nil || *command.Name == "" {
			result <- commandResult{err: fmt.Errorf("decode pi rpc get_commands response: command %d missing name", index)}
			return
		}
		if command.Source == nil || *command.Source == "" {
			result <- commandResult{err: fmt.Errorf("decode pi rpc get_commands response: command %d missing source", index)}
			return
		}
		commands = append(commands, Command{
			Name:        *command.Name,
			Description: command.Description,
			Source:      *command.Source,
			Location:    command.Location,
			Path:        command.Path,
		})
	}
	result <- commandResult{commands: commands}
}

func (p *Runtime) removeCommandRequest(id string) {
	p.mu.Lock()
	delete(p.pendingCommandRequests, id)
	p.mu.Unlock()
}

func (p *Runtime) takeCommandRequest(id string) chan commandResult {
	p.mu.Lock()
	defer p.mu.Unlock()
	result := p.pendingCommandRequests[id]
	delete(p.pendingCommandRequests, id)
	return result
}

func (p *Runtime) handleSettled() {
	p.mu.Lock()
	if p.pendingPromptResponses > 0 {
		p.settledWhilePromptPending = true
		p.mu.Unlock()
		return
	}
	p.active = false
	closing := p.closing
	p.mu.Unlock()
	if closing {
		if err := p.requestState(); err != nil {
			p.fail(fmt.Errorf("request pi rpc state: %w", err))
		}
	}
}

func (p *Runtime) handleMessage(raw json.RawMessage) {
	var message struct {
		Role         string `json:"role"`
		StopReason   string `json:"stopReason"`
		ErrorMessage string `json:"errorMessage"`
		Content      []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(raw, &message); err != nil {
		p.fail(fmt.Errorf("decode pi rpc message: %w", err))
		return
	}
	if message.Role != "assistant" {
		return
	}
	if message.StopReason == "error" || message.StopReason == "aborted" {
		if message.StopReason == "aborted" && p.consumeExpectedAbort() {
			return
		}
		if message.ErrorMessage == "" && message.StopReason == "error" {
			message.ErrorMessage = "assistant generation failed"
		}
		if message.ErrorMessage == "" {
			message.ErrorMessage = "assistant generation aborted"
		}
		p.fail(fmt.Errorf("pi rpc assistant: %s", message.ErrorMessage))
		return
	}
	for _, block := range message.Content {
		if block.Type != "text" || block.Text == "" {
			continue
		}
		text := strings.TrimSuffix(block.Text, "\n")
		for _, line := range strings.Split(text, "\n") {
			p.emitText(strings.TrimSuffix(line, "\r"))
		}
	}
}

func (p *Runtime) consumeExpectedAbort() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.pendingAborts) == 0 {
		return false
	}
	p.pendingAborts[0] = ""
	p.pendingAborts = p.pendingAborts[1:]
	return true
}

func (p *Runtime) finishAbort(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, pending := range p.pendingAborts {
		if pending != id {
			continue
		}
		copy(p.pendingAborts[i:], p.pendingAborts[i+1:])
		p.pendingAborts[len(p.pendingAborts)-1] = ""
		p.pendingAborts = p.pendingAborts[:len(p.pendingAborts)-1]
		return
	}
}

func (p *Runtime) requestState() error {
	p.mu.Lock()
	if p.failed != nil {
		err := p.failed
		p.mu.Unlock()
		return err
	}
	if p.stateRequested || p.stdinClosed {
		p.mu.Unlock()
		return nil
	}
	id := p.nextRequestIDLocked()
	p.stateRequested = true
	p.stateRequestID = id
	p.mu.Unlock()

	command := struct {
		ID   string `json:"id"`
		Type string `json:"type"`
	}{ID: id, Type: "get_state"}
	return p.writeJSON(command)
}

func (p *Runtime) Completed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.completed
}

func (p *Runtime) nextRequestIDLocked() string {
	p.nextID++
	return "a3-rpc-" + strconv.FormatUint(p.nextID, 10)
}

func (p *Runtime) writeJSON(value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	data = append(data, '\n')

	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	p.mu.Lock()
	closed := p.stdinClosed
	p.mu.Unlock()
	if closed {
		return ErrInputClosed
	}
	_, err = p.stdin.Write(data)
	return err
}

func (p *Runtime) closeStdin() error {
	p.mu.Lock()
	if p.stdinClosed {
		p.mu.Unlock()
		return nil
	}
	p.stdinClosed = true
	p.mu.Unlock()

	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	return p.stdin.Close()
}

func (p *Runtime) fail(err error) {
	p.mu.Lock()
	if p.failed != nil {
		recorded := p.failureRecorded
		p.mu.Unlock()
		<-recorded
		return
	}
	p.failed = err
	p.closing = true
	pendingCommands := p.pendingCommandRequests
	p.pendingCommandRequests = make(map[string]chan commandResult)
	recorded := p.failureRecorded
	p.mu.Unlock()
	defer close(recorded)
	for _, result := range pendingCommands {
		result <- commandResult{err: err}
	}

	p.setError(err)
	p.emitStderr(err.Error())
	_ = p.closeStdin()
}
