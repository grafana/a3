package testecho

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
)

type Choice struct {
	ID               string
	Label            string
	Description      string
	PermissionEffect string `json:"permissionEffect"`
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
	Respond   func(context.Context, Response) error
}

type RuntimeCallbacks struct {
	Interaction func(Interaction)
}

type Runtime struct {
	stdin     io.WriteCloser
	callbacks RuntimeCallbacks

	writeMu sync.Mutex
	mu      sync.Mutex
	pending map[string]bool
	closing bool
	closed  bool
	seen    bool
}

func NewRuntime(stdin io.WriteCloser, callbacks RuntimeCallbacks) *Runtime {
	if callbacks.Interaction == nil {
		callbacks.Interaction = func(Interaction) {}
	}
	return &Runtime{stdin: stdin, callbacks: callbacks, pending: make(map[string]bool)}
}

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

func (r *Runtime) FinishInput() error {
	r.mu.Lock()
	r.closing = true
	r.mu.Unlock()
	return r.closeIfIdle()
}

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
	err := r.stdin.Close()
	if errors.Is(err, os.ErrClosed) {
		return nil
	}
	return err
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
