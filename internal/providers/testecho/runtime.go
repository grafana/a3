package testecho

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
)

// Choice is one provider-normalized test interaction choice.
type Choice struct {
	// ID is the stable deterministic choice identifier.
	ID string
	// Label is the concise choice text.
	Label string
	// Description gives optional context about the choice.
	Description string
}

// Response is one provider-normalized test interaction response.
type Response struct {
	// ChoiceIDs contains the selected deterministic choice identifiers.
	ChoiceIDs []string
	// Text contains an optional free-text answer.
	Text string
	// Cancel requests deterministic cancellation.
	Cancel bool
}

// Interaction is one provider-normalized deterministic test prompt.
type Interaction struct {
	// ID identifies the deterministic prompt.
	ID string
	// ThreadID attributes the prompt to a deterministic child thread.
	ThreadID string
	// Kind classifies the deterministic prompt.
	Kind string
	// Title is a compact heading for the prompt.
	Title string
	// Prompt is the question presented to the caller.
	Prompt string
	// Choices contains the deterministic selectable answers.
	Choices []Choice
	// AllowText reports whether free text is accepted.
	AllowText bool
	// Multiple reports whether several choices may be selected.
	Multiple bool
	// Secret marks response material that must be redacted.
	Secret bool
	// Respond serializes one answer to the deterministic helper.
	Respond func(context.Context, Response) error
}

// RuntimeCallbacks project deterministic test prompts into root orchestration.
type RuntimeCallbacks struct {
	// Interaction receives deterministic provider prompts.
	Interaction func(Interaction)
}

// Runtime manages TestEcho's deterministic interaction protocol.
type Runtime struct {
	// stdin is the helper's response transport.
	stdin io.WriteCloser
	// callbacks project deterministic prompts into a3.
	callbacks RuntimeCallbacks

	// writeMu serializes response writes and stdin closure.
	writeMu sync.Mutex
	// mu protects all lifecycle and pending-request state below.
	mu sync.Mutex
	// pending records interaction IDs and whether a response is in flight.
	pending map[string]bool
	// closing reports that public input ownership has ended.
	closing bool
	// closed reports that stdin was physically closed.
	closed bool
	// seen reports that the helper emitted its deterministic prompt.
	seen bool
}

// NewRuntime creates a TestEcho interaction runtime over stdin.
func NewRuntime(stdin io.WriteCloser, callbacks RuntimeCallbacks) *Runtime {
	if callbacks.Interaction == nil {
		callbacks.Interaction = func(Interaction) {}
	}
	return &Runtime{stdin: stdin, callbacks: callbacks, pending: make(map[string]bool)}
}

// HandleLine consumes one deterministic interaction record.
func (r *Runtime) HandleLine(line string) {
	var event struct {
		Type      string   `json:"type"`
		ID        string   `json:"id"`
		ThreadID  string   `json:"threadId"`
		Kind      string   `json:"kind"`
		Title     string   `json:"title"`
		Prompt    string   `json:"prompt"`
		Choices   []Choice `json:"choices"`
		AllowText bool     `json:"allowText"`
		Multiple  bool     `json:"multiple"`
		Secret    bool     `json:"secret"`
	}
	if json.Unmarshal([]byte(line), &event) != nil || event.Type != "a3_interaction" || event.ID == "" {
		return
	}

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.seen = true
	r.pending[event.ID] = false
	r.mu.Unlock()

	choices := append([]Choice(nil), event.Choices...)
	r.callbacks.Interaction(Interaction{
		ID: event.ID, ThreadID: event.ThreadID, Kind: event.Kind, Title: event.Title,
		Prompt: event.Prompt, Choices: choices, AllowText: event.AllowText,
		Multiple: event.Multiple, Secret: event.Secret,
		Respond: func(ctx context.Context, response Response) error {
			return r.respond(ctx, event.ID, response)
		},
	})
}

func (r *Runtime) respond(ctx context.Context, id string, response Response) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	r.mu.Lock()
	responding, ok := r.pending[id]
	if !ok || responding {
		r.mu.Unlock()
		return fmt.Errorf("testecho interaction %q is no longer pending", id)
	}
	r.pending[id] = true
	r.mu.Unlock()

	err := r.writeJSON(struct {
		Type      string   `json:"type"`
		ID        string   `json:"id"`
		ChoiceIDs []string `json:"choiceIds"`
		Text      string   `json:"text"`
		Cancel    bool     `json:"cancel"`
	}{
		Type: "a3_interaction_response", ID: id,
		ChoiceIDs: append([]string(nil), response.ChoiceIDs...), Text: response.Text, Cancel: response.Cancel,
	})

	r.mu.Lock()
	delete(r.pending, id)
	r.mu.Unlock()
	if closeErr := r.closeIfIdle(); closeErr != nil {
		return errors.Join(err, closeErr)
	}
	return err
}

// FinishInput closes stdin once the deterministic interaction is answered.
func (r *Runtime) FinishInput() error {
	r.mu.Lock()
	r.closing = true
	r.mu.Unlock()
	return r.closeIfIdle()
}

// Stop closes the deterministic interaction protocol immediately.
func (r *Runtime) Stop() error {
	r.mu.Lock()
	r.closing = true
	r.seen = true
	clear(r.pending)
	r.mu.Unlock()
	return r.closeIfIdle()
}

func (r *Runtime) closeIfIdle() error {
	r.mu.Lock()
	closeNow := r.closing && r.seen && len(r.pending) == 0 && !r.closed
	r.mu.Unlock()
	if !closeNow {
		return nil
	}

	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	r.mu.Lock()
	if r.closed || !r.closing || !r.seen || len(r.pending) != 0 {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	r.mu.Unlock()
	return r.stdin.Close()
}

func (r *Runtime) writeJSON(value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	data = append(data, '\n')

	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	r.mu.Lock()
	closed := r.closed
	r.mu.Unlock()
	if closed {
		return io.ErrClosedPipe
	}
	_, err = r.stdin.Write(data)
	return err
}
