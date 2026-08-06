// Package codex implements Codex CLI command construction, event parsing, and
// the managed app-server runtime.
package codex

import (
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
	if err := validateSkillPolicy(req.Skills, req.ExtraArgs); err != nil {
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

func validateSkillPolicy(policy providers.SkillPolicy, args []string) error {
	if policy.IsZero() {
		return nil
	}
	for index, arg := range args {
		setting := ""
		feature := ""
		switch {
		case arg == "-c" || arg == "--config":
			if index+1 < len(args) {
				setting = args[index+1]
			}
		case arg == "--enable" || arg == "--disable":
			if index+1 < len(args) {
				feature = args[index+1]
			}
		case strings.HasPrefix(arg, "-c="):
			setting = strings.TrimPrefix(arg, "-c=")
		case strings.HasPrefix(arg, "--config="):
			setting = strings.TrimPrefix(arg, "--config=")
		case strings.HasPrefix(arg, "--enable="):
			feature = strings.TrimPrefix(arg, "--enable=")
		case strings.HasPrefix(arg, "--disable="):
			feature = strings.TrimPrefix(arg, "--disable=")
		}
		if isSkillConfigSetting(setting) {
			return fmt.Errorf("%w: typed Codex policy conflicts with native config %q", providers.ErrSkillPolicyUnsupported, setting)
		}
		feature = strings.TrimSpace(feature)
		if feature == "skills" || strings.HasPrefix(feature, "skills_") {
			return fmt.Errorf("%w: typed Codex policy conflicts with native feature flag %q", providers.ErrSkillPolicyUnsupported, arg)
		}
	}
	if policy.Mode != "" || len(policy.Skills) != 0 {
		mode := policy.Mode
		if mode == "" {
			mode = "default"
		}
		return fmt.Errorf("%w: Codex %s enforcement is unavailable", providers.ErrSkillPolicyUnsupported, mode)
	}
	return nil
}

func isSkillConfigSetting(setting string) bool {
	setting = strings.TrimSpace(setting)
	key, _, ok := strings.Cut(setting, "=")
	if !ok {
		return false
	}
	key = strings.TrimSpace(key)
	return key == "skills" || strings.HasPrefix(key, "skills.")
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
	Prompt       string
	Workdir      string
	Continuation string
	Model        string
	Sandbox      string
	ExtraRoots   []string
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
}

// Thread is one child-thread lifecycle snapshot.
type Thread struct {
	ID       string
	ParentID string
	Status   string
}

// Completion describes the terminal state of one Codex turn.
type Completion struct {
	Status string
	Err    error
}

type Choice = appserver.Choice

type Response = appserver.Response

type Interaction = appserver.Interaction

// RuntimeCallbacks project Codex protocol events into root orchestration.
type RuntimeCallbacks struct {
	Thread       func(Thread)
	Text         func(Text)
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
		Prompt: config.Prompt, Workdir: config.Workdir, Conversation: config.Continuation,
		Model: config.Model, Sandbox: config.Sandbox, ExtraRoots: config.ExtraRoots,
	}, appserver.Callbacks{
		Thread: func(event appserver.Thread) {
			if callbacks.Thread != nil {
				callbacks.Thread(Thread{ID: event.ID, ParentID: event.ParentID, Status: event.Status})
			}
		},
		Text: func(event appserver.Text) {
			if callbacks.Text != nil {
				callbacks.Text(Text{ID: event.ID, ThreadID: event.ThreadID, Delta: event.Delta})
			}
		},
		Activity: func(event appserver.Activity) {
			if callbacks.Activity != nil {
				callbacks.Activity(Activity{
					ID: event.ID, ThreadID: event.ThreadID, Kind: event.Kind, Status: event.Status,
					Label: event.Label, Detail: event.Detail,
				})
			}
		},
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
