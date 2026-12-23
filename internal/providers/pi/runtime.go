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

	"github.com/grafana/a3/internal/providers"
)

// ErrInputClosed reports a write after the Pi RPC input has begun closing.
var ErrInputClosed = errors.New("pi rpc input is closed")

var (
	ErrInteractionResponded       = errors.New("interaction already responded")
	ErrInvalidInteractionResponse = errors.New("invalid interaction response")
)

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
	SessionEntries func(json.RawMessage)
	Text           func(string)
	Interaction    func(Interaction)
	Continuation   func(string) error
	Error          func(error)
	Stderr         func(string)
	// ContextUsage receives the context window after each model reply, and
	// with the model's window when the turn settles.
	ContextUsage func(providers.ContextUsage)
	// Notice receives a reply that a3 writes for Pi, such as why Pi did not
	// compact. Pi's own replies arrive as session events instead.
	Notice func(string)
	// Compaction, SystemNotice, ExtensionStatus, ExtensionWidget and EditorText
	// forward Pi's compaction lifecycle and extension UI/error events.
	Compaction      func(CompactionEvent)
	SystemNotice    func(SystemNoticeEvent)
	ExtensionStatus func(ExtensionStatusEvent)
	ExtensionWidget func(ExtensionWidgetEvent)
	EditorText      func(string)
}

// Runtime manages one Pi JSONL RPC session.
type Runtime struct {
	sessionEntries      func(json.RawMessage)
	stdin               io.WriteCloser
	emitText            func(string)
	emitInteraction     func(Interaction)
	updateConversation  func(string) error
	setError            func(error)
	emitStderr          func(string)
	emitContextUsage    func(providers.ContextUsage)
	emitNotice          func(string)
	emitCompaction      func(CompactionEvent)
	emitSystemNotice    func(SystemNoticeEvent)
	emitExtensionStatus func(ExtensionStatusEvent)
	emitExtensionWidget func(ExtensionWidgetEvent)
	emitEditorText      func(string)

	writeMu sync.Mutex
	mu      sync.Mutex
	nextID  uint64

	active                    bool
	compacting                bool
	activeCompactionID        string
	compactionSeq             uint64
	noticeSeq                 uint64
	pendingPromptResponses    int
	settledWhilePromptPending bool
	pendingAssistantErr       error
	closing                   bool
	stateRequested            bool
	stateRequestID            string
	stdinClosed               bool
	completed                 bool
	failed                    error
	failureRecorded           chan struct{}
	pendingAborts             []string
	clearQueueID              string
	clearQueueDone            chan struct{}
	// contextUsage is the latest reply's context, sent again with the
	// model's window once the turn settles.
	contextUsage providers.ContextUsage
	// steers waits for Pi's answer to each steer, by request ID; a nil channel is a steer
	// whose caller stopped waiting.
	steers map[string]chan error
	// start is the rest of the turn's start while a3 waits for Pi's answer to
	// startRequestID, a startCommand. see turn.go.
	start          *TurnStart
	startWait      chan struct{}
	startRequestID string
	startCommand   string
	modelsQueried  bool
	reportedModels []piModelRef
	// startLeaf is the session's last entry before the prompt. With
	// wantEndEntries/readEntriesAtEnd, a3 reads the entries after it before the session
	// state, with endEntriesRequestID. see turn.go.
	startLeaf           string
	wantEndEntries      bool
	readEntriesAtEnd    bool
	endEntriesRequestID string
	// navigateResult, navigateErr, verifyNavLeaf, and expectedStartLeaf verify that an
	// internal __grafana_tree navigation command actually succeeded before sending the
	// turn's prompt. see turn.go.
	navigateResult    *piTreeCommandResult
	navigateErr       error
	verifyNavLeaf     bool
	expectedStartLeaf string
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
	if callbacks.ContextUsage == nil {
		callbacks.ContextUsage = func(providers.ContextUsage) {}
	}
	if callbacks.Notice == nil {
		callbacks.Notice = func(string) {}
	}
	if callbacks.Compaction == nil {
		callbacks.Compaction = func(CompactionEvent) {}
	}
	if callbacks.SystemNotice == nil {
		callbacks.SystemNotice = func(SystemNoticeEvent) {}
	}
	if callbacks.ExtensionStatus == nil {
		callbacks.ExtensionStatus = func(ExtensionStatusEvent) {}
	}
	if callbacks.ExtensionWidget == nil {
		callbacks.ExtensionWidget = func(ExtensionWidgetEvent) {}
	}
	if callbacks.EditorText == nil {
		callbacks.EditorText = func(string) {}
	}
	return &Runtime{
		sessionEntries:      callbacks.SessionEntries,
		stdin:               stdin,
		emitText:            callbacks.Text,
		emitInteraction:     callbacks.Interaction,
		updateConversation:  callbacks.Continuation,
		setError:            callbacks.Error,
		emitStderr:          callbacks.Stderr,
		emitContextUsage:    callbacks.ContextUsage,
		emitNotice:          callbacks.Notice,
		emitCompaction:      callbacks.Compaction,
		emitSystemNotice:    callbacks.SystemNotice,
		emitExtensionStatus: callbacks.ExtensionStatus,
		emitExtensionWidget: callbacks.ExtensionWidget,
		emitEditorText:      callbacks.EditorText,
		failureRecorded:     make(chan struct{}),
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

	if err := p.writeJSON(promptCommand(id, text, nil)); err != nil {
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
		// WillRetry is on agent_end; Reason is on compaction_start.
		WillRetry bool   `json:"willRetry"`
		Reason    string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(line), &envelope); err != nil {
		p.fail(fmt.Errorf("decode pi rpc line: %w", err))
		return
	}

	switch envelope.Type {
	case "response":
		p.handleResponse(envelope.ID, envelope.Command, envelope.Success, envelope.Error, envelope.Data)
	case "agent_start":
		p.handleAgentStart()
	case "agent_settled":
		p.handleSettled()
	// Pi 0.76 sends no agent_settled: a run ends with agent_end, which says whether Pi
	// retries it, and a compaction after it ends with compaction_end. get_state then
	// checks that nothing else runs.
	case "agent_end":
		if !envelope.WillRetry {
			p.handleSettled()
		}
	case "compaction_start":
		p.handleCompactionStart(envelope.Reason)
	case "compaction_end":
		p.handleCompactionEnd([]byte(line))
	case "auto_retry_start":
		p.handleAutoRetryStart([]byte(line))
	case "auto_retry_end":
		p.handleAutoRetryEnd([]byte(line))
	case "extension_error":
		p.handleExtensionError([]byte(line))
	case "message_end":
		p.handleMessage(envelope.Message)
	case "extension_ui_request":
		p.handleUIRequest([]byte(line))
	}
}

func (p *Runtime) handleAgentStart() {
	p.mu.Lock()
	p.active = true
	p.settledWhilePromptPending = false
	if p.wantEndEntries {
		p.readEntriesAtEnd = true
	}
	p.mu.Unlock()
}

func (p *Runtime) nextNoticeID(prefix string) string {
	p.mu.Lock()
	p.noticeSeq++
	seq := p.noticeSeq
	p.mu.Unlock()
	return fmt.Sprintf("%s-%d", prefix, seq)
}

func (p *Runtime) handleExtensionError(raw []byte) {
	var event struct {
		ExtensionPath string `json:"extensionPath"`
		Event         string `json:"event"`
		Error         string `json:"error"`
	}
	if json.Unmarshal(raw, &event) != nil {
		return
	}
	name := extensionDisplayName(event.ExtensionPath)
	title := name + " failed"
	if ev := strings.TrimSpace(event.Event); ev != "" {
		title += " during " + ev
	}
	detail := boundString(strings.TrimSpace(stripVT(event.Error)), maxExtensionErrorBytes)
	p.mu.Lock()
	if p.startCommand == "navigate" && p.navigateErr == nil {
		msg := detail
		if msg == "" {
			msg = title
		}
		p.navigateErr = fmt.Errorf("pi rpc navigate: %s", msg)
	}
	p.mu.Unlock()
	p.emitSystemNotice(SystemNoticeEvent{
		ID:      p.nextNoticeID("ext-error"),
		Level:   "error",
		Title:   title,
		Message: detail,
		Source:  "extension_error",
	})
}

func (p *Runtime) handleAutoRetryStart(raw []byte) {
	var event struct {
		Attempt      int    `json:"attempt"`
		MaxAttempts  int    `json:"maxAttempts"`
		DelayMs      int    `json:"delayMs"`
		ErrorMessage string `json:"errorMessage"`
	}
	if json.Unmarshal(raw, &event) != nil {
		return
	}
	p.mu.Lock()
	p.active = true
	if p.wantEndEntries {
		p.readEntriesAtEnd = true
	}
	p.mu.Unlock()
	attempt := max(event.Attempt, 1)
	maxAttempts := max(event.MaxAttempts, attempt)
	title := fmt.Sprintf("Retrying request (%d/%d)", attempt, maxAttempts)
	if event.DelayMs >= 1000 {
		title += fmt.Sprintf(" in %ds", (event.DelayMs+500)/1000)
	}
	detail := boundString(strings.TrimSpace(stripVT(withoutStack(event.ErrorMessage))), maxExtensionErrorBytes)
	p.emitSystemNotice(SystemNoticeEvent{
		ID:      "auto-retry",
		Level:   "warning",
		Title:   title,
		Message: detail,
		Source:  "auto_retry",
	})
}

func (p *Runtime) handleAutoRetryEnd(raw []byte) {
	var event struct {
		Success    bool   `json:"success"`
		Attempt    int    `json:"attempt"`
		FinalError string `json:"finalError"`
	}
	if json.Unmarshal(raw, &event) != nil {
		return
	}
	if event.Success {
		p.mu.Lock()
		p.pendingAssistantErr = nil
		p.mu.Unlock()
		p.emitSystemNotice(SystemNoticeEvent{
			ID:     "auto-retry",
			Level:  "info",
			Title:  fmt.Sprintf("Recovered after retry (%d)", max(event.Attempt, 1)),
			Source: "auto_retry",
		})
		return
	}
	detail := boundString(strings.TrimSpace(stripVT(withoutStack(event.FinalError))), maxExtensionErrorBytes)
	if detail == "" {
		detail = "Pi auto-retry failed."
	}
	p.mu.Lock()
	p.pendingAssistantErr = fmt.Errorf("pi rpc assistant: %s", detail)
	p.mu.Unlock()
	p.emitSystemNotice(SystemNoticeEvent{
		ID:      "auto-retry",
		Level:   "error",
		Title:   fmt.Sprintf("Retry failed after %d attempts", max(event.Attempt, 1)),
		Message: detail,
		Source:  "auto_retry",
	})
}

func promptDispositionHandled(data json.RawMessage) bool {
	if len(data) == 0 {
		return false
	}
	var payload struct {
		Disposition string `json:"disposition"`
	}
	return json.Unmarshal(data, &payload) == nil && payload.Disposition == "handled"
}

func (p *Runtime) handleResponse(id, command string, success *bool, errorMessage string, data json.RawMessage) {
	if command == "abort" {
		p.finishAbort(id)
	}
	if success == nil {
		p.fail(errors.New("decode pi rpc response: missing success"))
		return
	}
	if command == "get_entries" && *success && p.sessionEntries != nil {
		p.sessionEntries(append(json.RawMessage(nil), data...))
	}
	if p.answerClearQueue(id, *success, data) || p.answerStartStep(id, *success, errorMessage, data) || p.answerEndEntries(id) {
		return
	}

	handledCommand := command == "prompt" && *success && promptDispositionHandled(data)
	p.mu.Lock()
	requestState := false
	if command == "prompt" {
		requestState = p.promptAnsweredLocked(handledCommand)
	}
	isStateResponse := command == "get_state" && p.stateRequested && id == p.stateRequestID
	p.mu.Unlock()

	// Pi refuses to compact a short session; that is its answer, not a failure. Grafana-
	// local patch.
	if command == "compact" && !*success {
		p.compactRefused(errorMessage)
		return
	}
	// A refused steer leaves the turn running.
	steered := command == "prompt" && p.answerSteer(id, *success, errorMessage)
	if !*success && !steered {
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

	if command == "compact" {
		p.compacted(data)
		return
	}
	if !isStateResponse {
		return
	}

	var state struct {
		SessionID           string `json:"sessionId"`
		SessionFile         string `json:"sessionFile"`
		IsStreaming         bool   `json:"isStreaming"`
		IsCompacting        bool   `json:"isCompacting"` //
		PendingMessageCount int    `json:"pendingMessageCount"`
		Model               *struct {
			ContextWindow int `json:"contextWindow"`
		} `json:"model"`
	}
	if err := json.Unmarshal(data, &state); err != nil {
		p.fail(fmt.Errorf("decode pi rpc state: %w", err))
		return
	}

	p.mu.Lock()
	busy := state.IsStreaming || state.IsCompacting || state.PendingMessageCount > 0 || p.active || p.compacting || p.pendingPromptResponses > 0
	if busy {
		p.stateRequested = false
		p.active = true
		if p.wantEndEntries {
			p.readEntriesAtEnd = true
		}
	}
	pendingErr := p.pendingAssistantErr
	p.mu.Unlock()
	if busy {
		return
	}

	p.mu.Lock()
	usage := p.contextUsage
	p.mu.Unlock()
	if state.Model != nil && state.Model.ContextWindow > 0 && usage.Used > 0 {
		usage.Limit = state.Model.ContextWindow
		p.emitContextUsage(usage)
	}
	// Prefer the exact sessionFile path when Pi provides it so worktree moves
	// and forks always resume the exact file even across different cwds.
	continuation := state.SessionFile
	if continuation == "" {
		continuation = state.SessionID
	}
	if continuation != "" {
		if err := p.updateConversation(continuation); err != nil {
			p.fail(fmt.Errorf("update pi conversation: %w", err))
			return
		}
	}
	if pendingErr != nil {
		p.fail(pendingErr)
		return
	}
	if err := p.closeStdin(); err != nil {
		p.fail(fmt.Errorf("close pi rpc stdin: %w", err))
		return
	}
	p.mu.Lock()
	p.completed = true
	p.wakeStartWaitersLocked()
	p.mu.Unlock()
}

// promptAnsweredLocked counts an answered prompt. It reports whether the
// turn settled while the prompt waited (or completed synchronously as an
// extension command), so the session state is due.
func (p *Runtime) promptAnsweredLocked(handledCommand bool) bool {
	if p.pendingPromptResponses == 0 {
		return false
	}
	p.pendingPromptResponses--
	if handledCommand && !p.compacting {
		p.settledWhilePromptPending = true
	}
	if p.pendingPromptResponses == 0 && p.closing && p.settledWhilePromptPending {
		p.settledWhilePromptPending = false
		p.active = false
		return true
	}
	return false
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
		CustomType   string `json:"customType"`
		Display      bool   `json:"display"`
		Summary      string `json:"summary"`
		// string or block content, see contentBlocks.
		Content json.RawMessage `json:"content"`
		// the reply's usage.
		Usage *struct {
			Input       int `json:"input"`
			CacheRead   int `json:"cacheRead"`
			CacheWrite  int `json:"cacheWrite"`
			TotalTokens int `json:"totalTokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &message); err != nil {
		p.fail(fmt.Errorf("decode pi rpc message: %w", err))
		return
	}
	switch message.Role {
	case "custom":
		if !message.Display {
			return
		}
		blocks, err := contentBlocks(message.Content)
		if err != nil {
			return
		}
		var parts []string
		for _, block := range blocks {
			if (block.Type == "" || block.Type == "text") && block.Text != "" {
				parts = append(parts, block.Text)
			}
		}
		text := boundString(strings.TrimSpace(stripVT(strings.Join(parts, "\n"))), maxExtensionNoticeBytes)
		if text == "" {
			return
		}
		p.emitSystemNotice(SystemNoticeEvent{
			ID:         p.nextNoticeID("custom"),
			Level:      "info",
			CustomType: strings.TrimSpace(message.CustomType),
			Message:    text,
			Source:     "custom_message",
		})
		return
	case "branchSummary":
		summary := boundString(strings.TrimSpace(stripVT(message.Summary)), maxCompactionSummaryB)
		if summary == "" {
			return
		}
		p.emitSystemNotice(SystemNoticeEvent{
			ID:      p.nextNoticeID("branch-summary"),
			Level:   "info",
			Title:   "Branch summary",
			Message: summary,
			Source:  "branch_summary",
		})
		return
	case "assistant":
	default:
		return
	}
	if usage := message.Usage; usage != nil && usage.TotalTokens > 0 {
		report := providers.ContextUsage{Used: usage.TotalTokens, Input: usage.Input + usage.CacheRead + usage.CacheWrite}
		p.mu.Lock()
		p.contextUsage = report
		p.mu.Unlock()
		p.emitContextUsage(report)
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
		err := fmt.Errorf("pi rpc assistant: %s", withoutStack(message.ErrorMessage))
		p.mu.Lock()
		deferError := message.StopReason == "error" && p.active
		if deferError {
			p.pendingAssistantErr = err
		}
		p.mu.Unlock()
		if !deferError {
			p.fail(err)
		}
		return
	}
	p.mu.Lock()
	p.pendingAssistantErr = nil
	p.mu.Unlock()
	blocks, err := contentBlocks(message.Content)
	if err != nil {
		p.fail(fmt.Errorf("decode pi rpc message: %w", err))
		return
	}
	for _, block := range blocks {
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

	if waiting, err := p.requestEndEntriesLocked(); waiting {
		return err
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
	p.wakeStartWaitersLocked()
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
	p.endSteersLocked(err)
	recorded := p.failureRecorded
	p.mu.Unlock()
	defer close(recorded)

	p.setError(err)
	p.emitStderr(err.Error())
	_ = p.closeStdin()
}

// withoutStack drops the JavaScript stack trace that Pi appends to some errors as "; stack=…", such
// as a failed sign-in refresh. The reason comes before it, and the chat shows the error as it is.
func withoutStack(message string) string {
	if i := strings.Index(message, "; stack="); i >= 0 {
		return message[:i]
	}
	return message
}
