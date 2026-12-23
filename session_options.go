package a3

import (
	"context"
	"errors"
	"fmt"

	provideracp "github.com/grafana/a3/internal/providers/acp"
)

// SessionOptionsEvent reports the choices an ACP agent offers for the
// session, before the first prompt and after the requested model is
// selected, because the thought levels depend on the model.
type SessionOptionsEvent struct {
	SessionOptions
}

func (SessionOptionsEvent) streamEvent() {}

// SessionOptions are the models, session modes and thought levels an ACP
// agent offers. Each list is empty when the agent offers no such option.
type SessionOptions struct {
	Models        []SessionChoice `json:"models"`
	CurrentModel  string          `json:"currentModel"`
	Modes         []SessionChoice `json:"modes"`
	CurrentMode   string          `json:"currentMode"`
	ThoughtLevels []SessionChoice `json:"thoughtLevels"`
}

// SessionChoice is one value of a session option. ID is the value to send
// back, as Request.Model, Request.SessionMode or Request.ThoughtLevel.
type SessionChoice struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Params describe optional native model parameters. Choice IDs are opaque:
	// pass a returned ID back unchanged when selecting that choice.
	Params []SessionParam `json:"params"`
}

// SessionParam is one parameter of a model value.
type SessionParam struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Effort marks the model's effort, such as its reasoning level. A model
	// has at most one.
	Effort  bool            `json:"effort"`
	Default string          `json:"default"`
	Values  []SessionChoice `json:"values"`
}

// DescribeSession opens a session of an ACP provider and returns the choices
// it offers, without sending a prompt. The provider may keep the empty session
// in its own history. Prompt content, continuation and turn-only controls are
// ignored and reported through WithWarningHandler. ACP model, mode and thought
// level selections are retained. For CursorSDK it lists the account's models,
// as the SDK's Cursor.models.list() does, ignoring those session selections too.
// Launch, provider and security configuration retain their normal validation.
func (c *Client) DescribeSession(ctx context.Context, req Request) (SessionOptions, error) {
	req = c.operationRequest("DescribeSession", req)
	if !usesACP(req.Provider) && req.Provider != CursorSDK {
		return SessionOptions{}, fmt.Errorf("provider %q has no session options to describe", req.Provider)
	}
	req.describe = true
	req.Env = describeEnv(req)
	conversation, err := c.Start(ctx, req)
	if err != nil {
		return SessionOptions{}, err
	}
	var options *SessionOptions
	for event := range conversation.Stream(ctx) {
		if described, ok := event.(SessionOptionsEvent); ok {
			options = &described.SessionOptions
		}
	}
	if _, err := conversation.Wait(ctx); err != nil {
		return SessionOptions{}, err
	}
	if options == nil {
		return SessionOptions{}, errors.New("the agent did not describe its session")
	}
	return *options, nil
}

// appendSessionOptions delivers the session's choices in stream order.
func (r *Conversation) appendSessionOptions(options provideracp.SessionOptions) {
	event := SessionOptionsEvent{SessionOptions{
		Models:        sessionChoices(options.Models),
		CurrentModel:  options.CurrentModel,
		Modes:         sessionChoices(options.Modes),
		CurrentMode:   options.CurrentMode,
		ThoughtLevels: sessionChoices(options.ThoughtLevels),
	}}
	r.deliverStreamOperation(func() string {
		r.streamMu.Lock()
		defer r.streamMu.Unlock()
		r.appendStreamLocked(event)
		return ""
	})
}

func sessionChoices(choices []provideracp.SessionChoice) []SessionChoice {
	out := make([]SessionChoice, 0, len(choices))
	for _, choice := range choices {
		out = append(out, SessionChoice{ID: choice.ID, Name: choice.Name})
	}
	return out
}
