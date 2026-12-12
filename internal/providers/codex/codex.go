// Package codex implements Codex CLI command construction, event parsing, and
// the managed app-server runtime.
package codex

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/grafana/a3/internal/providers"
	appserver "github.com/grafana/a3/internal/providers/codex/internal/appserver"
)

// Build returns the Codex CLI command for req.
func Build(req providers.Request) (providers.CommandSpec, error) {
	if err := rejectManagedArgs(req.ExtraArgs,
		"--stdio", "--listen", "--ws-auth", "--ws-token-file", "--ws-token-sha256", "--ws-shared-secret-file", "--ws-issuer", "--ws-audience", "--ws-max-clock-skew-seconds",
	); err != nil {
		return providers.CommandSpec{}, err
	}
	args := []string{"app-server", "--stdio"}
	args = append(args, req.ExtraArgs...)
	return providers.CommandSpec{
		Path:    commandPath(req, "A3_CODEX_BIN", "codex"),
		Args:    args,
		Env:     req.Env,
		Workdir: req.Workdir,
	}, nil
}

type message struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

// Parse interprets one Codex app-server notification. Managed Codex runs use
// Runtime for the full protocol; Parse keeps exact-command capture provider-aware.
func Parse(data string) providers.StreamEvent {
	var native message
	if err := json.Unmarshal([]byte(data), &native); err != nil || native.Method == "" {
		return providers.StreamEvent{}
	}
	event := providers.StreamEvent{Recognized: true}
	switch native.Method {
	case "thread/started":
		var params struct {
			Thread struct {
				ID string `json:"id"`
			} `json:"thread"`
		}
		if json.Unmarshal(native.Params, &params) == nil {
			event.Continuation = params.Thread.ID
		}
	case "item/agentMessage/delta":
		var params struct {
			ItemID string `json:"itemId"`
			Delta  string `json:"delta"`
		}
		if json.Unmarshal(native.Params, &params) == nil && params.Delta != "" {
			event.Text = append(event.Text, providers.TextFragment{ID: params.ItemID, Delta: params.Delta})
		}
	case "item/completed":
		var params struct {
			Item struct {
				ID      string          `json:"id"`
				Type    string          `json:"type"`
				Text    string          `json:"text"`
				Message json.RawMessage `json:"message"`
				Content json.RawMessage `json:"content"`
			} `json:"item"`
		}
		if json.Unmarshal(native.Params, &params) == nil && params.Item.Type == "agentMessage" {
			text := params.Item.Text
			if text == "" {
				text = messageText(params.Item.Message)
			}
			if text == "" {
				text = contentText(params.Item.Content)
			}
			if text != "" {
				event.Text = append(event.Text, providers.TextFragment{ID: params.Item.ID, Text: text, Complete: true})
			}
		}
	case "error":
		var params struct {
			WillRetry bool `json:"willRetry"`
			Error     struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(native.Params, &params) == nil && !params.WillRetry {
			event.Err = fmt.Errorf("codex app-server: %s", params.Error.Message)
		}
	}
	return event
}

func messageText(raw json.RawMessage) string {
	var value struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &value) != nil || (value.Role != "" && value.Role != "assistant") {
		return ""
	}
	return contentText(value.Content)
}

func contentText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	for _, block := range blocks {
		if block.Type == "" || block.Type == "text" {
			text += block.Text
		}
	}
	return text
}

// RuntimeConfig contains the values needed to start one managed Codex turn.
type RuntimeConfig struct {
	Goal                  *providers.GoalAction
	ForkOnBusy            bool
	GroupQuestions        bool
	Prompt                string
	Workdir               string
	Continuation          string
	Model                 string
	Sandbox               string
	Ephemeral             bool
	Config                map[string]any
	DeveloperInstructions string
	ApprovalPolicy        string
	ApprovalsReviewer     string
	Compact               bool
	ImagePaths            []string
	CollaborationMode     string
	RevertBeforeTurn      string
	// Skills are sent as skill items after the prompt's text.
	Skills []Skill
}

// Text is one Codex assistant text delta.
type Text struct {
	ID       string
	ThreadID string
	Delta    string
}

// Activity is one Codex activity normalized by the provider runtime.
type Activity struct {
	ID       string
	ThreadID string
	Kind     string
	Status   string
	Label    string
	Detail   string
	// ExitCode is a finished command's exit code.
	ExitCode *int
	// Diff is a file change's unified diff.
	Diff string
	// MCP is an MCP tool call's server, tool, arguments, result and view.
	MCP *providers.MCPCall
}

// Thread is one child-thread lifecycle snapshot.
type Thread struct {
	ID       string
	ParentID string
	Status   string
	// Title names the thread for the user, such as the agent's name.
	Title string
}

// Completion describes the terminal state of one Codex turn.
type Completion struct {
	Status string
	Err    error
}

type Choice = appserver.Choice

// Skill is a skill item of a turn.
type Skill = appserver.Skill

type Response = appserver.Response

type Interaction = appserver.Interaction

// RuntimeCallbacks project Codex protocol events into root orchestration.
type RuntimeCallbacks struct {
	Goal   func(*providers.Goal)
	Thread func(Thread)
	Text   func(Text)
	// Reasoning receives reasoning summary deltas.
	Reasoning func(Text)
	// TextEnd receives the end of an assistant message after which the turn
	// goes on.
	TextEnd func(Text)
	// ContextUsage receives each thread's context window after a model call.
	ContextUsage func(providers.ContextUsage)
	Activity     func(Activity)
	Interaction  func(Interaction)
	Continuation func(string) error
	Complete     func(Completion)
	Error        func(error)
}

// Runtime manages Codex's private app-server protocol for one turn.
type Runtime struct {
	inner *appserver.Runtime
}

// NewRuntime creates a managed Codex app-server runtime over stdin.
func NewRuntime(stdin io.Writer, config RuntimeConfig, callbacks RuntimeCallbacks) *Runtime {
	inner := appserver.New(stdin, appserver.Config{
		ForkOnBusy:     config.ForkOnBusy,
		GroupQuestions: config.GroupQuestions,
		Prompt:         config.Prompt, Workdir: config.Workdir, Conversation: config.Continuation,
		Model: config.Model, Sandbox: config.Sandbox, Ephemeral: config.Ephemeral,
		Config: config.Config, DeveloperInstructions: config.DeveloperInstructions,
		ApprovalPolicy: config.ApprovalPolicy, ApprovalsReviewer: config.ApprovalsReviewer,
		Compact: config.Compact, ImagePaths: config.ImagePaths, CollaborationMode: config.CollaborationMode,
		RevertBeforeTurn: config.RevertBeforeTurn, Skills: config.Skills, Goal: config.Goal,
	}, appserver.Callbacks{
		Thread: func(event appserver.Thread) {
			if callbacks.Thread != nil {
				callbacks.Thread(Thread{ID: event.ID, ParentID: event.ParentID, Status: event.Status, Title: event.Title})
			}
		},
		Text: func(event appserver.Text) {
			if callbacks.Text != nil {
				callbacks.Text(Text{ID: event.ID, ThreadID: event.ThreadID, Delta: event.Delta})
			}
		},
		Reasoning: func(event appserver.Text) {
			if callbacks.Reasoning != nil {
				callbacks.Reasoning(Text{ID: event.ID, ThreadID: event.ThreadID, Delta: event.Delta})
			}
		},
		TextEnd: func(event appserver.Text) {
			if callbacks.TextEnd != nil {
				callbacks.TextEnd(Text{ID: event.ID, ThreadID: event.ThreadID})
			}
		},
		Activity: func(event appserver.Activity) {
			if callbacks.Activity != nil {
				callbacks.Activity(Activity{
					ID: event.ID, ThreadID: event.ThreadID, Kind: event.Kind, Status: event.Status,
					Label: event.Label, Detail: event.Detail, ExitCode: event.ExitCode, Diff: event.Diff, MCP: event.MCP,
				})
			}
		},
		Goal:         callbacks.Goal,
		ContextUsage: callbacks.ContextUsage,
		Interaction:  callbacks.Interaction,
		Conversation: callbacks.Continuation,
		Complete: func(completion appserver.Completion) {
			if callbacks.Complete != nil {
				callbacks.Complete(Completion{Status: completion.Status, Err: completion.Err})
			}
		},
		Error: callbacks.Error,
	})
	return &Runtime{inner: inner}
}

// Start begins the app-server initialization handshake.
func (r *Runtime) Start() error { return r.inner.Start() }

// HandleLine consumes one app-server JSONL record.
func (r *Runtime) HandleLine(line string) { r.inner.HandleLine(line) }

// Interrupt asks app-server to interrupt the active turn.
func (r *Runtime) Interrupt() error { return r.inner.Interrupt() }

// Steer adds text to the active turn.
func (r *Runtime) Steer(ctx context.Context, text string) error { return r.inner.Steer(ctx, text) }

// StopThread interrupts one subagent's running turn.
func (r *Runtime) StopThread(ctx context.Context, threadID string) error {
	return r.inner.StopThread(ctx, threadID)
}

// MCPRequest sends one MCP Apps request on the run's thread.
func (r *Runtime) MCPRequest(ctx context.Context, method string, params map[string]any) (json.RawMessage, error) {
	return r.inner.MCPRequest(ctx, method, params)
}

// ControlGoal runs a native goal RPC on the active thread.
func (r *Runtime) ControlGoal(ctx context.Context, action providers.GoalAction) (*providers.Goal, error) {
	return r.inner.ControlGoal(ctx, action)
}

// EndGoals releases goal waiters and timers after an unexpected process exit.
func (r *Runtime) EndGoals() { r.inner.EndGoals() }

// Stop interrupts and settles the active turn.
func (r *Runtime) Stop() error { return r.inner.Stop() }

// Completed reports whether a terminal turn notification was received.
func (r *Runtime) Completed() bool { return r.inner.Completed() }

func commandPath(req providers.Request, envKey, fallback string) string {
	if req.CommandPath != "" {
		return req.CommandPath
	}
	if value := os.Getenv(envKey); value != "" {
		return value
	}
	return fallback
}

func rejectManagedArgs(args []string, names ...string) error {
	for _, arg := range args {
		for _, name := range names {
			if arg == name || strings.HasPrefix(arg, name+"=") {
				return fmt.Errorf("provider transport flag %q is managed by a3", arg)
			}
		}
	}
	return nil
}
