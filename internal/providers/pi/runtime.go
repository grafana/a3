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
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/grafana/a3/internal/providers"
)

// ErrInputClosed reports a write after the Pi RPC input has begun closing.
var ErrInputClosed = errors.New("pi rpc input is closed")

const maxPiDisplayBytes = 1024

// RuntimeCallbacks project Pi RPC state into root orchestration.
type RuntimeCallbacks struct {
	Text         func(string)
	Stream       func(providers.StreamEvent)
	Continuation func(string) error
	Error        func(error)
	Stderr       func(string)
	Interaction  func(providers.Interaction) providers.InteractionHandle
}

// Runtime manages one Pi JSONL RPC session.
type Runtime struct {
	stdin               io.WriteCloser
	emitText            func(string)
	emitStream          func(providers.StreamEvent)
	updateConversation  func(string) error
	setError            func(error)
	emitStderr          func(string)
	registerInteraction func(providers.Interaction) providers.InteractionHandle

	writeMu        sync.Mutex
	closeOnce      sync.Once
	closeErr       error
	mu             sync.Mutex
	nextID         uint64
	activityIDs    map[string]string
	activityLabels map[string]string
	nextActivity   uint64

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
}

// NewRuntime creates a managed Pi JSONL RPC runtime over stdin.
func NewRuntime(stdin io.WriteCloser, callbacks RuntimeCallbacks) *Runtime {
	if callbacks.Text == nil {
		callbacks.Text = func(string) {}
	}
	if callbacks.Stream == nil {
		callbacks.Stream = func(providers.StreamEvent) {}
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
		stdin:               stdin,
		emitText:            callbacks.Text,
		emitStream:          callbacks.Stream,
		updateConversation:  callbacks.Continuation,
		setError:            callbacks.Error,
		emitStderr:          callbacks.Stderr,
		registerInteraction: callbacks.Interaction,
		failureRecorded:     make(chan struct{}),
		activityIDs:         make(map[string]string),
		activityLabels:      make(map[string]string),
	}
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
		Type        string          `json:"type"`
		ID          string          `json:"id"`
		Command     string          `json:"command"`
		Success     *bool           `json:"success"`
		Error       string          `json:"error"`
		Data        json.RawMessage `json:"data"`
		Method      string          `json:"method"`
		Message     json.RawMessage `json:"message"`
		Title       string          `json:"title"`
		Options     []string        `json:"options"`
		Timeout     int64           `json:"timeout"`
		Placeholder string          `json:"placeholder"`
		Prefill     string          `json:"prefill"`
		ToolName    string          `json:"toolName"`
	}
	if err := json.Unmarshal([]byte(line), &envelope); err != nil {
		p.fail(fmt.Errorf("decode pi rpc line: %w", err))
		return
	}
	if event := Parse(line); event.Recognized {
		p.normalizeStreamEvent(&event, envelope.ToolName)
		p.emitStream(event)
	}

	switch envelope.Type {
	case "response":
		p.handleResponse(envelope.ID, envelope.Command, envelope.Success, envelope.Error, envelope.Data)
	case "agent_settled":
		p.handleSettled()
	case "message_end":
		p.handleMessage(envelope.Message)
	case "extension_ui_request":
		p.handleUIRequest(envelope.ID, envelope.Method, envelope.Title, envelope.Message,
			envelope.Options, envelope.Timeout, envelope.Placeholder, envelope.Prefill)
	}
}

func (p *Runtime) normalizeStreamEvent(event *providers.StreamEvent, toolName string) {
	if event == nil || len(event.Activities) == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for index := range event.Activities {
		activity := &event.Activities[index]
		nativeID := activity.ID
		publicID := p.activityIDs[nativeID]
		if publicID == "" {
			p.nextActivity++
			publicID = fmt.Sprintf("a3-pi-activity-%d", p.nextActivity)
			if nativeID != "" {
				p.activityIDs[nativeID] = publicID
			}
		}
		label := safePiDisplay(toolName)
		if label == "" {
			label = p.activityLabels[nativeID]
		}
		if label == "" {
			label = "Pi tool"
		}
		activity.ID = publicID
		activity.Label = label
		activity.Detail = ""
		if nativeID != "" {
			p.activityLabels[nativeID] = label
		}
		if activity.Status != "running" && nativeID != "" {
			delete(p.activityIDs, nativeID)
			delete(p.activityLabels, nativeID)
		}
	}
}

func (p *Runtime) handleResponse(id, command string, success *bool, errorMessage string, data json.RawMessage) {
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

func (p *Runtime) handleUIRequest(id, method, title string, rawMessage json.RawMessage, options []string, timeout int64, placeholder, prefill string) {
	switch method {
	case "select", "confirm", "input", "editor":
	default:
		return
	}
	if p.registerInteraction == nil {
		if err := p.writeUIResponse(context.Background(), id, providers.InteractionResponse{Cancel: true}, method, options); err != nil {
			p.fail(fmt.Errorf("cancel pi rpc dialog: %w", err))
		}
		return
	}
	var message string
	if len(rawMessage) > 0 {
		if err := json.Unmarshal(rawMessage, &message); err != nil {
			if writeErr := p.writeUIResponse(context.Background(), id, providers.InteractionResponse{Cancel: true}, method, options); writeErr != nil {
				p.fail(fmt.Errorf("cancel malformed pi rpc dialog: %w", writeErr))
			}
			return
		}
	}
	kind := providers.InteractionQuestionText
	safeTitle := safePiDisplay(title)
	switch method {
	case "confirm":
		kind = providers.InteractionQuestionConfirm
	case "editor":
		kind = providers.InteractionQuestionEditor
	case "select":
		kind = providers.InteractionQuestionSelect
	}
	questionOptions := make([]providers.InteractionOption, 0, len(options))
	for _, option := range options {
		questionOptions = append(questionOptions, providers.InteractionOption{Label: safePiDisplay(option)})
	}
	detail := safePiDisplay(placeholder)
	if method == "editor" {
		detail = safePiDisplay(prefill)
	}
	message = safePiDisplay(message)
	var deadline time.Time
	if timeout > 0 {
		deadline = time.Now().Add(time.Duration(timeout) * time.Millisecond)
	}
	p.registerInteraction(providers.Interaction{
		Kind:     providers.InteractionKindQuestion,
		Title:    safeTitle,
		Message:  firstNonEmpty(message, detail),
		Deadline: deadline,
		Questions: []providers.InteractionQuestion{{
			Prompt: safeTitle, Kind: kind, Required: true, Options: questionOptions,
		}},
		Respond: func(ctx context.Context, response providers.InteractionResponse) error {
			if err := p.writeUIResponse(ctx, id, response, method, options); err != nil {
				if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
					p.fail(fmt.Errorf("respond to pi rpc dialog: %w", err))
				}
				return err
			}
			return nil
		},
	})
}

func (p *Runtime) writeUIResponse(ctx context.Context, id string, response providers.InteractionResponse, method string, options []string) error {
	if response.Cancel {
		return p.writeJSONContext(ctx, struct {
			Type      string `json:"type"`
			ID        string `json:"id"`
			Cancelled bool   `json:"cancelled"`
		}{Type: "extension_ui_response", ID: id, Cancelled: true})
	}
	if len(response.Answers) != 1 || response.Answers[0].Question != 0 {
		return errors.New("invalid normalized Pi dialog response")
	}
	answer := response.Answers[0]
	if method == "confirm" {
		if len(answer.Values) != 1 {
			return errors.New("invalid normalized Pi confirmation response")
		}
		confirmed, err := strconv.ParseBool(answer.Values[0])
		if err != nil {
			return errors.New("invalid normalized Pi confirmation response")
		}
		return p.writeJSONContext(ctx, struct {
			Type      string `json:"type"`
			ID        string `json:"id"`
			Confirmed bool   `json:"confirmed"`
		}{Type: "extension_ui_response", ID: id, Confirmed: confirmed})
	}
	if method == "select" {
		if len(answer.Options) != 1 || answer.Options[0] < 0 || answer.Options[0] >= len(options) {
			return errors.New("invalid normalized Pi selection response")
		}
		return p.writeJSONContext(ctx, struct {
			Type  string `json:"type"`
			ID    string `json:"id"`
			Value string `json:"value"`
		}{Type: "extension_ui_response", ID: id, Value: options[answer.Options[0]]})
	}
	if len(answer.Values) != 1 {
		return errors.New("invalid normalized Pi text response")
	}
	return p.writeJSONContext(ctx, struct {
		Type  string `json:"type"`
		ID    string `json:"id"`
		Value string `json:"value"`
	}{Type: "extension_ui_response", ID: id, Value: answer.Values[0]})
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func safePiDisplay(value string) string {
	value = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		if unicode.Is(unicode.Cf, r) || unicode.IsControl(r) {
			return -1
		}
		return r
	}, value)
	value = strings.TrimSpace(value)
	if len(value) <= maxPiDisplayBytes {
		return value
	}
	const ellipsis = "…"
	end := maxPiDisplayBytes - len(ellipsis)
	for end > 0 && !utf8.RuneStart(value[end]) {
		end--
	}
	return strings.TrimSpace(value[:end]) + ellipsis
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

func (p *Runtime) writeJSONContext(ctx context.Context, value any) error {
	return providers.RunCancellableWrite(ctx, p.closeStdin, func() error {
		return p.writeJSON(value)
	})
}

func (p *Runtime) closeStdin() error {
	p.closeOnce.Do(func() {
		p.mu.Lock()
		p.stdinClosed = true
		p.mu.Unlock()
		p.closeErr = p.stdin.Close()
	})
	return p.closeErr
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
	recorded := p.failureRecorded
	p.mu.Unlock()
	defer close(recorded)

	p.setError(err)
	p.emitStderr(err.Error())
	_ = p.closeStdin()
}
