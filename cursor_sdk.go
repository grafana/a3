package a3

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	providercursorsdk "github.com/grafana/a3/internal/providers/cursorsdk"
	"github.com/grafana/a3/pkg/cursorsdk"
	"github.com/grafana/a3/pkg/proc"
)

// configureCursorSDK drives the Cursor SDK worker. The worker runs one turn
// and exits, so a3 asks it to end once the turn settles.
func (r *Conversation) configureCursorSDK(subprocess proc.Process) {
	options := r.req.CursorSDK
	sources := make([]string, 0, len(options.SettingSources))
	for _, source := range options.SettingSources {
		sources = append(sources, string(source))
	}
	servers := make([]providercursorsdk.MCPServer, 0, len(r.req.MCPServers))
	for _, server := range r.req.MCPServers {
		servers = append(servers, providercursorsdk.MCPServer{
			Name: server.Name, URL: server.URL, Headers: server.Headers, PreapprovedTools: server.PreapprovedTools,
			Command: server.Command, Args: server.Args, Env: server.Env,
		})
	}
	mode := options.Mode
	if mode == "" {
		mode = cursorsdk.ModeAgent
	}
	var sandbox *bool
	switch options.Sandbox {
	case cursorsdk.SandboxEnabled:
		enabled := true
		sandbox = &enabled
	case cursorsdk.SandboxDisabled:
		enabled := false
		sandbox = &enabled
	}
	r.cursorSDK = providercursorsdk.New(subprocess.Stdin(), providercursorsdk.Config{
		SDKDir: options.SDKDir, APIKey: options.APIKey, AgentID: string(r.req.Continuation),
		Workdir: r.spec.Workdir, Model: r.req.Model, Mode: string(mode),
		Sandbox: sandbox, LocalNetwork: options.LocalNetwork, AutoReview: options.AutoReview, SettingSources: sources,
		MCPServers: servers, Prompt: r.req.Prompt, Images: r.images, Summarize: options.Summarize,
		Models: r.req.describe, Login: r.req.cursorSDKLogin,
	}, providercursorsdk.Callbacks{
		LoginURL: r.req.cursorSDKLoginURL,
		Text: func(event providercursorsdk.Text) {
			r.appendStreamDeltaForThread(event.ID, event.Delta, ThreadID(event.ThreadID))
		},
		Reasoning: func(event providercursorsdk.Text) {
			r.appendReasoning(event.ID, event.Delta, ThreadID(event.ThreadID))
		},
		Activity: func(event providercursorsdk.Activity) {
			r.appendActivityAtCurrentText(ActivityEvent{
				ID: "cursor-sdk:" + event.ID, ThreadID: ThreadID(event.ThreadID), Kind: ActivityKind(event.Kind),
				Status: Status(event.Status), Label: event.Label, Detail: event.Detail, Tool: event.Tool,
				ExitCode: event.ExitCode, Diff: event.Diff, Time: time.Now(),
			})
		},
		Thread: func(event providercursorsdk.Thread) {
			r.appendThreadWithOrigin(ThreadEvent{ID: ThreadID(event.ID), Status: Status(event.Status), Title: event.Title, Prompt: event.Prompt}, false)
		},
		ContextUsage: r.appendContextUsage,
		Continuation: func(id string) error {
			r.captureContinuation(id)
			return nil
		},
		Models: r.appendCursorSDKModels,
		Complete: func(completion providercursorsdk.Completion) {
			r.completeProviderTurn(providerCompletion{Status: completion.Status, Err: completion.Err})
		},
		Error: func(err error) {
			r.setProtocolError(err)
			r.shutdownProvider()
		},
	})
}

// appendCursorSDKModels reports the account's models as session options, the
// way an ACP agent describes its session.
func (r *Conversation) appendCursorSDKModels(models []providercursorsdk.Model) {
	choices := make([]SessionChoice, 0, len(models))
	for _, model := range models {
		var params []SessionParam
		for _, param := range model.Params {
			values := make([]SessionChoice, 0, len(param.Values))
			for _, value := range param.Values {
				values = append(values, SessionChoice{ID: value.ID, Name: value.Name})
			}
			params = append(params, SessionParam{
				ID: param.ID, Name: param.Name, Effort: param.Effort, Default: param.Default, Values: values,
			})
		}
		choices = append(choices, SessionChoice{ID: model.ID, Name: model.Name, Params: params})
	}
	event := SessionOptionsEvent{SessionOptions{Models: choices}}
	r.deliverStreamOperation(func() string {
		r.streamMu.Lock()
		defer r.streamMu.Unlock()
		r.appendStreamLocked(event)
		return ""
	})
}

// cursorSDKCredential is the user API key that Cursor's browser sign-in
// minted. Keep it secret: a3 never logs it.
type cursorSDKCredential struct {
	APIKey string `json:"apiKey"`
	// Email is the signed-in account, when Cursor reported it.
	Email string `json:"email,omitempty"`
	// ExpiresAtMs is when the key expires, in Unix milliseconds; zero when
	// it does not.
	ExpiresAtMs int64 `json:"apiKeyExpiresAtMs,omitempty"`
}

// signInCursorSDK signs the user in with Cursor's browser sign-in through
// the Cursor SDK and returns the key Cursor minted. onURL receives the page
// the user opens to sign in. Canceling ctx ends the sign-in. req names the
// Node (CommandPath) and the SDK (CursorSDK.SDKDir); apiKeyName names the key
// in the user's Cursor dashboard. The key travels from the worker in a 0600
// file in a private folder, never on stdout.
func (c *Client) signInCursorSDK(ctx context.Context, req Request, apiKeyName string, onURL func(url string)) (cursorSDKCredential, error) {
	dir, err := os.MkdirTemp("", "a3-cursor-sdk-login-*")
	if err != nil {
		return cursorSDKCredential{}, fmt.Errorf("create the sign-in folder: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	file := filepath.Join(dir, "credential.json")
	req.Provider = CursorSDK
	req.Prompt, req.Continuation = "", ""
	req.cursorSDKLogin = &providercursorsdk.Login{APIKeyName: apiKeyName, CredentialFile: file}
	req.cursorSDKLoginURL = onURL
	conversation, err := c.Start(ctx, req)
	if err != nil {
		return cursorSDKCredential{}, err
	}
	if _, err := conversation.Wait(ctx); err != nil {
		return cursorSDKCredential{}, err
	}
	data, err := os.ReadFile(file) //nolint:gosec // The file a3 named in its own private folder.
	if err != nil {
		return cursorSDKCredential{}, fmt.Errorf("read the Cursor sign-in: %w", err)
	}
	var credential cursorSDKCredential
	if err := json.Unmarshal(data, &credential); err != nil || credential.APIKey == "" {
		return cursorSDKCredential{}, errors.New("the Cursor sign-in returned no key")
	}
	return credential, nil
}
