package claude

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
	"unicode"
	"unicode/utf8"

	"github.com/grafana/a3/internal/providers"
)

const (
	initializeSubtype  = "initialize"
	canUseToolSubtype  = "can_use_tool"
	elicitationSubtype = "elicitation"
)

// RuntimeConfig contains the values needed by one managed Claude stream-JSON
// connection.
type RuntimeConfig struct {
	Prompt       string
	Interactions bool
}

// RuntimeCallbacks project Claude protocol records into provider-neutral root
// orchestration. Native control IDs and payloads remain inside this package.
type RuntimeCallbacks struct {
	Event       func(providers.StreamEvent)
	Error       func(error)
	Interaction func(providers.Interaction) providers.InteractionHandle
}

// Runtime owns Claude's bidirectional stream-JSON protocol. All writes share
// one serialized writer because user messages and control responses may be
// produced by different goroutines.
type Runtime struct {
	stdin     io.WriteCloser
	config    RuntimeConfig
	callbacks RuntimeCallbacks

	writeMu   sync.Mutex
	sendMu    sync.Mutex
	closeOnce sync.Once
	closeErr  error
	mu        sync.Mutex
	nextID    uint64

	started      bool
	initialized  bool
	initializeID string
	queued       []string
	completed    bool
	sawResult    bool
	outstanding  int
	finishInput  bool
	closed       bool
	failed       bool
	requests     map[string]*claudeControlRequest
	activityIDs  map[string]string
	nextActivity uint64
}

// NewRuntime creates a managed Claude stream-JSON runtime over stdin.
func NewRuntime(stdin io.WriteCloser, config RuntimeConfig, callbacks RuntimeCallbacks) *Runtime {
	return &Runtime{
		stdin: stdin, config: config, callbacks: callbacks,
		queued:      []string{config.Prompt},
		requests:    make(map[string]*claudeControlRequest),
		activityIDs: make(map[string]string),
	}
}

// Start sends Claude's required SDK-style initialization request. The initial
// user message is sent only after the correlated success response arrives.
func (r *Runtime) Start() error {
	r.sendMu.Lock()
	defer r.sendMu.Unlock()
	r.mu.Lock()
	if r.started {
		r.mu.Unlock()
		return errors.New("Claude runtime already started")
	}
	if r.closed {
		r.mu.Unlock()
		return io.ErrClosedPipe
	}
	r.started = true
	r.nextID++
	r.initializeID = fmt.Sprintf("a3-control-%d", r.nextID)
	id := r.initializeID
	r.mu.Unlock()

	if err := r.write(map[string]any{
		"type":       "control_request",
		"request_id": id,
		"request": map[string]any{
			"subtype": initializeSubtype,
			"hooks":   nil,
		},
	}); err != nil {
		r.fail(fmt.Errorf("write Claude initialization: %w", err))
		return err
	}
	return nil
}

// Send queues or writes one user message. Messages received before the
// initialization acknowledgement retain their original order.
func (r *Runtime) Send(ctx context.Context, text string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	r.sendMu.Lock()
	defer r.sendMu.Unlock()
	r.mu.Lock()
	if r.closed || r.finishInput {
		r.mu.Unlock()
		return io.ErrClosedPipe
	}
	if !r.started {
		r.mu.Unlock()
		return errors.New("Claude runtime has not started")
	}
	if !r.initialized {
		r.queued = append(r.queued, text)
		r.mu.Unlock()
		return nil
	}
	r.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return err
	}
	if err := r.writeUserLocked(text); err != nil {
		r.fail(fmt.Errorf("write Claude user message: %w", err))
		return err
	}
	return nil
}

// FinishInput marks public input complete without prematurely closing the
// physical pipe Claude still needs for control responses. The pipe closes after
// the current terminal result, or immediately when that result already arrived.
func (r *Runtime) FinishInput() error {
	r.sendMu.Lock()
	defer r.sendMu.Unlock()
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	r.finishInput = true
	closeNow := r.sawResult && r.outstanding == 0
	r.mu.Unlock()
	if !closeNow {
		return nil
	}
	return r.closeStdin()
}

// Completed reports whether the most recently submitted user turn produced a
// terminal result record.
func (r *Runtime) Completed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.completed
}

// Close settles provider-owned requests and closes the physical transport.
// It is safe to call after process EOF or during shutdown.
func (r *Runtime) Close() error {
	r.mu.Lock()
	r.closed = true
	requests := make([]*claudeControlRequest, 0, len(r.requests))
	for _, request := range r.requests {
		requests = append(requests, request)
	}
	r.requests = make(map[string]*claudeControlRequest)
	r.mu.Unlock()
	for _, request := range requests {
		request.cancel()
	}
	return r.closeStdin()
}

// HandleLine consumes one Claude stream-JSON record.
func (r *Runtime) HandleLine(line string) {
	var envelope claudeWireEnvelope
	if err := json.Unmarshal([]byte(line), &envelope); err != nil || envelope.Type == "" {
		r.fail(errors.New("decode Claude stream JSON"))
		return
	}
	switch envelope.Type {
	case "control_response":
		r.handleControlResponse(envelope.Response)
		return
	case "control_request":
		r.handleControlRequest(envelope.RequestID, envelope.Request)
		return
	case "control_cancel_request":
		r.handleControlCancel(envelope.RequestID)
		return
	}
	if envelope.Type == "result" {
		if err := validateClaudeResult([]byte(line)); err != nil {
			r.fail(err)
			return
		}
	}

	event := Parse(line)
	r.normalizeStreamEvent(&event)
	if event.Recognized && r.callbacks.Event != nil {
		r.callbacks.Event(event)
	}
	if envelope.Type == "result" {
		r.completeTurn()
	}
	if event.Err != nil {
		r.failTerminalResult(event.Err)
		return
	}
}

type claudeWireEnvelope struct {
	Type      string          `json:"type"`
	RequestID string          `json:"request_id"`
	Request   json.RawMessage `json:"request"`
	Response  json.RawMessage `json:"response"`
}

func validateClaudeResult(raw []byte) error {
	var result struct {
		Type      string `json:"type"`
		Subtype   string `json:"subtype"`
		SessionID string `json:"session_id"`
		IsError   *bool  `json:"is_error"`
	}
	if err := json.Unmarshal(raw, &result); err != nil || result.Type != "result" || result.Subtype == "" || result.SessionID == "" || result.IsError == nil {
		return errors.New("decode Claude result: missing required fields")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return errors.New("decode Claude result")
	}
	if encoded, ok := fields["result"]; ok && !bytes.Equal(bytes.TrimSpace(encoded), []byte("null")) {
		var message string
		if json.Unmarshal(encoded, &message) != nil {
			return errors.New("decode Claude result: invalid result text")
		}
	}
	return nil
}

func (r *Runtime) normalizeStreamEvent(event *providers.StreamEvent) {
	if event == nil || len(event.Activities) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for index := range event.Activities {
		activity := &event.Activities[index]
		nativeID := activity.ID
		publicID := r.activityIDs[nativeID]
		if publicID == "" {
			r.nextActivity++
			publicID = fmt.Sprintf("a3-claude-activity-%d", r.nextActivity)
			if nativeID != "" {
				r.activityIDs[nativeID] = publicID
			}
		}
		activity.ID = publicID
		activity.Label = safeClaudeDisplay(activity.Label)
		activity.Detail = safeClaudeDisplay(activity.Detail)
		if activity.Status != "running" && nativeID != "" {
			delete(r.activityIDs, nativeID)
		}
	}
}

func (r *Runtime) handleControlResponse(raw json.RawMessage) {
	var response struct {
		Subtype   string `json:"subtype"`
		RequestID string `json:"request_id"`
		Error     string `json:"error"`
	}
	if json.Unmarshal(raw, &response) != nil || response.RequestID == "" {
		r.fail(errors.New("decode Claude control response"))
		return
	}
	r.sendMu.Lock()
	defer r.sendMu.Unlock()
	r.mu.Lock()
	if response.RequestID != r.initializeID || r.initialized {
		r.mu.Unlock()
		return
	}
	if response.Subtype != "success" {
		r.mu.Unlock()
		r.fail(errors.New("Claude initialization failed"))
		return
	}
	r.initialized = true
	queued := append([]string(nil), r.queued...)
	r.queued = nil
	r.mu.Unlock()

	for _, text := range queued {
		if err := r.writeUserLocked(text); err != nil {
			r.fail(fmt.Errorf("write Claude initial user message: %w", err))
			return
		}
	}
}

func (r *Runtime) handleControlRequest(id string, raw json.RawMessage) {
	if id == "" || len(bytes.TrimSpace(raw)) == 0 || !json.Valid(raw) {
		r.fail(errors.New("decode Claude control request"))
		return
	}
	var header struct {
		Subtype string `json:"subtype"`
	}
	if json.Unmarshal(raw, &header) != nil || header.Subtype == "" {
		if err := r.writeControlError(id, "Invalid control request"); err != nil {
			r.fail(fmt.Errorf("write Claude control error: %w", err))
		}
		return
	}
	var err error
	switch header.Subtype {
	case canUseToolSubtype:
		err = r.handleCanUseTool(id, raw)
	case elicitationSubtype:
		err = r.handleElicitation(id, raw)
	default:
		err = r.writeControlError(id, "Unsupported control request")
	}
	if err != nil {
		r.fail(fmt.Errorf("handle Claude control request: %w", err))
	}
}

func (r *Runtime) handleControlCancel(id string) {
	if id == "" {
		return
	}
	r.mu.Lock()
	request := r.requests[id]
	if request != nil {
		delete(r.requests, id)
	}
	r.mu.Unlock()
	if request != nil {
		request.cancel()
	}
}

func (r *Runtime) completeTurn() {
	r.sendMu.Lock()
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		r.sendMu.Unlock()
		return
	}
	if r.outstanding == 0 {
		r.mu.Unlock()
		r.sendMu.Unlock()
		r.fail(errors.New("unexpected Claude result without a submitted turn"))
		return
	}
	r.outstanding--
	r.sawResult = true
	r.completed = r.outstanding == 0
	closeNow := r.finishInput && r.completed
	requests := make([]*claudeControlRequest, 0, len(r.requests))
	for _, request := range r.requests {
		requests = append(requests, request)
	}
	r.requests = make(map[string]*claudeControlRequest)
	r.mu.Unlock()
	r.sendMu.Unlock()
	for _, request := range requests {
		request.cancel()
	}
	if closeNow {
		if err := r.closeStdin(); err != nil && !errors.Is(err, os.ErrClosed) && !errors.Is(err, io.ErrClosedPipe) {
			r.fail(fmt.Errorf("close Claude input after result: %w", err))
		}
	}
}

func (r *Runtime) detachRequests() []*claudeControlRequest {
	r.mu.Lock()
	requests := make([]*claudeControlRequest, 0, len(r.requests))
	for _, request := range r.requests {
		requests = append(requests, request)
	}
	r.requests = make(map[string]*claudeControlRequest)
	r.mu.Unlock()
	return requests
}

func (r *Runtime) writeUserLocked(text string) error {
	err := r.write(map[string]any{
		"type":       "user",
		"session_id": "",
		"message": map[string]any{
			"role":    "user",
			"content": text,
		},
		"parent_tool_use_id": nil,
	})
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.outstanding++
	r.completed = false
	r.mu.Unlock()
	return nil
}

func (r *Runtime) writeControlSuccess(id string, response any) error {
	return r.writeControlSuccessContext(context.Background(), id, response)
}

func (r *Runtime) writeControlSuccessContext(ctx context.Context, id string, response any) error {
	return r.writeContext(ctx, map[string]any{
		"type": "control_response",
		"response": map[string]any{
			"subtype": "success", "request_id": id, "response": response,
		},
	})
}

func (r *Runtime) writeControlError(id, message string) error {
	return r.write(map[string]any{
		"type": "control_response",
		"response": map[string]any{
			"subtype": "error", "request_id": id, "error": message,
		},
	})
}

func (r *Runtime) write(value any) error {
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	r.mu.Lock()
	closed := r.closed
	r.mu.Unlock()
	if closed {
		return io.ErrClosedPipe
	}
	_, err = r.stdin.Write(encoded)
	return err
}

func (r *Runtime) writeContext(ctx context.Context, value any) error {
	return providers.RunCancellableWrite(ctx, r.closeStdin, func() error {
		return r.write(value)
	})
}

func (r *Runtime) closeStdin() error {
	r.closeOnce.Do(func() {
		r.mu.Lock()
		r.closed = true
		r.mu.Unlock()
		r.closeErr = r.stdin.Close()
		if errors.Is(r.closeErr, os.ErrClosed) || errors.Is(r.closeErr, io.ErrClosedPipe) {
			r.closeErr = nil
		}
	})
	return r.closeErr
}

func (r *Runtime) fail(err error) {
	r.recordFailure(err, false)
}

func (r *Runtime) failTerminalResult(err error) {
	r.recordFailure(err, true)
}

func (r *Runtime) recordFailure(err error, allowClosed bool) {
	if err == nil {
		return
	}
	r.mu.Lock()
	if r.failed || (r.closed && !allowClosed) {
		r.mu.Unlock()
		return
	}
	r.failed = true
	r.mu.Unlock()
	requests := r.detachRequests()
	for _, request := range requests {
		request.fail(err)
	}
	if closeErr := r.closeStdin(); closeErr != nil {
		err = errors.Join(err, fmt.Errorf("close Claude input: %w", closeErr))
	}
	if r.callbacks.Error != nil {
		r.callbacks.Error(err)
	}
}

func validJSONObject(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	return len(raw) >= 2 && raw[0] == '{' && json.Valid(raw)
}

func normalizedClaudeAnswers(questionCount int, values []providers.InteractionAnswer) (map[int]providers.InteractionAnswer, error) {
	result := make(map[int]providers.InteractionAnswer, len(values))
	for _, answer := range values {
		if answer.Question < 0 || answer.Question >= questionCount {
			return nil, errors.New("normalized answer references an unknown Claude question")
		}
		if _, duplicate := result[answer.Question]; duplicate {
			return nil, errors.New("normalized Claude question was answered twice")
		}
		result[answer.Question] = answer
	}
	return result, nil
}

func safeClaudeDisplay(value string) string {
	value = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) || (unicode.IsControl(r) && r != '\n' && r != '\t') {
			return -1
		}
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		return r
	}, value)
	value = strings.TrimSpace(value)
	if len(value) <= maxActivityDetailBytes {
		return value
	}
	const ellipsis = "…"
	end := maxActivityDetailBytes - len(ellipsis)
	for end > 0 && !utf8.ValidString(value[:end]) {
		end--
	}
	return value[:end] + ellipsis
}
