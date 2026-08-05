package pi

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"
)

type uiRequest struct {
	ID          string   `json:"id"`
	Method      string   `json:"method"`
	Title       string   `json:"title"`
	Message     string   `json:"message"`
	Options     []string `json:"options"`
	Placeholder string   `json:"placeholder"`
	Prefill     string   `json:"prefill"`
	Timeout     *uint64  `json:"timeout"`
}

func (p *Runtime) handleUIRequest(raw []byte) {
	var request uiRequest
	if err := json.Unmarshal(raw, &request); err != nil {
		p.fail(fmt.Errorf("decode pi rpc dialog: %w", err))
		return
	}
	if request.Method != "select" && request.Method != "confirm" && request.Method != "input" && request.Method != "editor" {
		return
	}
	if request.ID == "" {
		p.fail(fmt.Errorf("decode pi rpc %s dialog: missing id", request.Method))
		return
	}

	interaction := Interaction{ID: request.ID}
	var respond func(Response) error
	switch request.Method {
	case "select":
		interaction.Kind = "selection"
		interaction.Title = "Select"
		interaction.Prompt = request.Title
		allowed := make(map[string]struct{}, len(request.Options))
		for _, option := range request.Options {
			interaction.Choices = append(interaction.Choices, Choice{ID: option, Label: option})
			allowed[option] = struct{}{}
		}
		respond = func(response Response) error {
			if response.Cancel {
				if err := cancellationOnly(response); err != nil {
					return err
				}
				return p.writeDialogResponse(request.ID, map[string]any{"cancelled": true})
			}
			if response.Text != "" || len(response.ChoiceIDs) != 1 {
				return fmt.Errorf("%w: select exactly one choice", ErrInvalidInteractionResponse)
			}
			selected := response.ChoiceIDs[0]
			if _, ok := allowed[selected]; !ok {
				return fmt.Errorf("%w: unknown choice", ErrInvalidInteractionResponse)
			}
			return p.writeDialogResponse(request.ID, map[string]any{"value": selected})
		}
	case "confirm":
		interaction.Kind = "permission"
		interaction.Title = request.Title
		interaction.Prompt = request.Message
		interaction.Choices = []Choice{{ID: "yes", Label: "Yes"}, {ID: "no", Label: "No"}}
		respond = func(response Response) error {
			if response.Cancel {
				if err := cancellationOnly(response); err != nil {
					return err
				}
				return p.writeDialogResponse(request.ID, map[string]any{"cancelled": true})
			}
			if response.Text != "" || len(response.ChoiceIDs) != 1 {
				return fmt.Errorf("%w: select yes or no", ErrInvalidInteractionResponse)
			}
			var confirmed bool
			switch response.ChoiceIDs[0] {
			case "yes":
				confirmed = true
			case "no":
			default:
				return fmt.Errorf("%w: unknown choice", ErrInvalidInteractionResponse)
			}
			return p.writeDialogResponse(request.ID, map[string]any{"confirmed": confirmed})
		}
	case "input":
		interaction.Kind = "text"
		interaction.Title = request.Title
		interaction.Prompt = request.Placeholder
		interaction.AllowText = true
		respond = p.textInteractionResponder(request.ID)
	case "editor":
		interaction.Kind = "editor"
		interaction.Title = request.Title
		interaction.Prompt = request.Prefill
		interaction.AllowText = true
		respond = p.textInteractionResponder(request.ID)
	}
	interaction.Respond, interaction.Canceled = guardedInteractionResponse(
		piInteractionTimeout(request.Timeout), respond,
	)
	p.publishInteraction(interaction)
}

func (p *Runtime) textInteractionResponder(id string) func(Response) error {
	return func(response Response) error {
		if response.Cancel {
			if err := cancellationOnly(response); err != nil {
				return err
			}
			return p.writeDialogResponse(id, map[string]any{"cancelled": true})
		}
		if len(response.ChoiceIDs) > 0 {
			return fmt.Errorf("%w: choices are not accepted", ErrInvalidInteractionResponse)
		}
		return p.writeDialogResponse(id, map[string]any{"value": response.Text})
	}
}

// publishInteraction forwards a dialog or cancels it when no root callback is installed.
func (p *Runtime) publishInteraction(interaction Interaction) {
	if p.emitInteraction != nil {
		p.emitInteraction(interaction)
		return
	}
	if err := interaction.Respond(context.Background(), Response{Cancel: true}); err != nil {
		p.fail(fmt.Errorf("cancel unhandled pi rpc dialog: %w", err))
	}
}

func (p *Runtime) writeDialogResponse(id string, fields map[string]any) error {
	response := map[string]any{"type": "extension_ui_response", "id": id}
	for key, value := range fields {
		response[key] = value
	}
	return p.writeJSON(response)
}

// guardedInteractionResponse makes timeout and reply settlement atomic so a
// late response cannot write to the native transport.
func guardedInteractionResponse(timeout time.Duration, respond func(Response) error) (func(context.Context, Response) error, <-chan struct{}) {
	var mu sync.Mutex
	resolved := false
	canceled := make(chan struct{})
	var timer *time.Timer
	if timeout >= 0 {
		timer = time.AfterFunc(timeout, func() {
			mu.Lock()
			defer mu.Unlock()
			if resolved {
				return
			}
			resolved = true
			close(canceled)
		})
	}
	reply := func(ctx context.Context, response Response) error {
		if err := piInteractionContextError(ctx); err != nil {
			return err
		}
		mu.Lock()
		defer mu.Unlock()
		if resolved {
			return ErrInteractionResponded
		}
		if err := respond(response); err != nil {
			return err
		}
		resolved = true
		if timer != nil {
			timer.Stop()
		}
		return nil
	}
	return reply, canceled
}

func piInteractionTimeout(milliseconds *uint64) time.Duration {
	if milliseconds == nil {
		return -1
	}
	const maxMilliseconds = uint64((1<<63 - 1) / int64(time.Millisecond))
	if *milliseconds > maxMilliseconds {
		return time.Duration(1<<63 - 1)
	}
	return time.Duration(*milliseconds) * time.Millisecond
}

func cancellationOnly(response Response) error {
	if len(response.ChoiceIDs) > 0 || response.Text != "" {
		return fmt.Errorf("%w: cancellation must not include an answer", ErrInvalidInteractionResponse)
	}
	return nil
}

func piInteractionContextError(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
		return nil
	}
}
