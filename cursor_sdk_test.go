package a3

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/grafana/a3/pkg/cursorsdk"
)

// fakeSDK is a stand-in for @cursor/sdk that the real worker loads. It
// records what the worker passed to it in $FAKE_SDK_RECORD. The message
// text picks the run's behaviour: "hang" runs until it is cancelled,
// "wait-steer" finishes once it is steered, and "call-tool" calls every
// custom tool and writes each result as text, and "sandbox" runs
// $FAKE_SANDBOX_COMMAND through the sandbox helper, as the SDK runs a shell
// command, and writes its output as text. A run reports fakeUsage once it
// has written Hello, as the SDK's Run.usage, and with its RunResult.
const fakeSDK = `
import { spawnSync } from "node:child_process";
import { mkdtempSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

const fakeUsage = { inputTokens: 120, outputTokens: 30, cacheReadTokens: 400, cacheWriteTokens: 50, totalTokens: 600, reasoningTokens: 5 };

function makeAgent(agentId, createOptions) {
  return {
    agentId,
    close() {},
    async summarize() {
      return { id: "run-s", async wait() { return { id: "run-s", status: "finished", result: "summary" }; }, async cancel() {} };
    },
    async send(message, options) {
      const { onDelta, ...sendOptions } = options;
      // As in @cursor/sdk 1.5.2: a send's local.customTools, else the agent's.
      // A top-level customTools is not an SDK option, and the SDK ignores it.
      const customTools = sendOptions.local?.customTools ?? createOptions.local?.customTools ?? {};
      writeFileSync(process.env.FAKE_SDK_RECORD, JSON.stringify({ agentId, createOptions, message, sendOptions }));
      let finish;
      const done = new Promise((resolve) => { finish = resolve; });
      const run = {
        id: "run-1",
        async wait() { return done; },
        async cancel() { finish({ id: "run-1", status: "cancelled" }); },
        async steer(text) {
          await onDelta({ update: { type: "text-delta", text: " steered:" + text } });
          if (message.text === "wait-steer") finish({ id: "run-1", status: "finished" });
          return "complete_delivered";
        },
      };
      setTimeout(async () => {
        if (message.text === "sandbox") {
          // As in @cursor/sdk 1.5.2: the host's helper, else the one it finds;
          // the policy in a 0600 file. Without ~/.cursor/sandbox.json the
          // policy has no network.
          const helper = createOptions.local.sandboxOptions.binaryPath ?? process.env.FAKE_SANDBOX_HELPER;
          const policy = join(mkdtempSync(join(tmpdir(), "fake-sdk-")), "sandbox-policy");
          writeFileSync(policy, JSON.stringify({ sandbox: { type: "workspace_readwrite", cwd: createOptions.local.cwd, networkAccess: false } }), { mode: 0o600 });
          const command = JSON.parse(process.env.FAKE_SANDBOX_COMMAND);
          const out = spawnSync(helper, ["--policy", policy, "--", ...command], { cwd: createOptions.local.cwd, encoding: "utf8" });
          await onDelta({ update: { type: "text-delta", text: out.stdout } });
          if (out.stderr) console.error(out.stderr);
          finish({ id: "run-1", status: "finished" });
          return;
        }
        if (message.text === "call-tool") {
          for (const [name, tool] of Object.entries(customTools)) {
            const result = await tool.execute({ text: "hi" }, { toolCallId: "t1" });
            await onDelta({ update: { type: "text-delta", text: name + "=" + JSON.stringify(result) + ";" } });
          }
          finish({ id: "run-1", status: "finished" });
          return;
        }
        await onDelta({ update: { type: "text-delta", text: "Hello" } });
        run.usage = fakeUsage;
        await onDelta({ update: { type: "tool-call-completed", callId: "c1", modelCallId: "m",
          toolCall: { type: "createPlan", args: { plan: "1. Write it." }, result: { status: "success", value: {} } } } });
        if (message.text !== "hang" && message.text !== "wait-steer") finish({ id: "run-1", status: "finished", usage: fakeUsage });
      }, 10);
      return run;
    },
  };
}

export const Agent = {
  async create(options) { return makeAgent("agent-new", options); },
  async resume(id, options) { return makeAgent(id, options); },
};

export const Cursor = {
  // The second entry has odd field types, the third no ID: neither may fail
  // the list.
  models: { async list() {
    // A real account lists far more than a pipe buffer holds.
    if (process.env.FAKE_MODELS === "many") {
      return Array.from({ length: 2000 }, (_, i) => ({ id: "model-" + i, displayName: "Model number " + i + " ".repeat(40) }));
    }
    return [
    { id: "composer-2", displayName: "Composer 2" },
    { id: "fast-model", displayName: "Fast", parameters: [{ id: "fast", values: "odd" }],
      variants: [{ params: [{ id: "fast", value: true }, { id: 7 }], displayName: "Fast on", isDefault: "yes" }] },
    { displayName: "No ID" },
  ]; } },
  auth: {
    async login({ onLoginUrl, signal, store, apiKeyName }) {
      if (store !== null) throw new Error("the worker must keep the key out of the SDK's own store");
      onLoginUrl("https://cursor.test/login?name=" + encodeURIComponent(apiKeyName));
      if (process.env.FAKE_LOGIN === "hang") {
        await new Promise((_, reject) => signal.addEventListener("abort", () => reject(new Error("Login was cancelled."))));
      }
      return { apiKey: "minted-secret-key", email: "user@example.com", apiKeyExpiresAtMs: 4102444800000 };
    },
  },
};

export async function createAgentPlatform() {
  return { checkpointStore: { async loadLatest() { return { tokenDetails: { usedTokens: 10, maxTokens: 100 } }; } } };
}
`

// fakeSDKDir writes fakeSDK where the worker loads @cursor/sdk from, and
// returns the folder and the record file.
func fakeSDKDir(t *testing.T) (string, string, string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	dir := t.TempDir()
	entry := filepath.Join(dir, "node_modules", "@cursor", "sdk", "dist", "esm")
	if err := os.MkdirAll(entry, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(entry, "index.js"), []byte(fakeSDK), 0o600); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(t.TempDir(), "record.json")
	t.Setenv("FAKE_SDK_RECORD", record)
	return node, dir, record
}

func startFakeSDK(t *testing.T, req Request) *Conversation {
	t.Helper()
	client := New()
	t.Cleanup(func() { _ = client.Close() })
	conversation, err := client.Start(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	return conversation
}

func TestCursorSDKRunsATurnThroughTheWorker(t *testing.T) {
	node, sdkDir, record := fakeSDKDir(t)
	conversation := startFakeSDK(t, Request{
		Provider: CursorSDK, CommandPath: node, Workdir: t.TempDir(), Prompt: "Hi", Model: "composer-2[fast=true]",
		CursorSDK: cursorsdk.Options{
			SDKDir: sdkDir, APIKey: "secret-key", Mode: cursorsdk.ModePlan, Sandbox: cursorsdk.SandboxEnabled,
			SettingSources: []cursorsdk.SettingSource{cursorsdk.SettingUser},
		},
		MCPServers: []MCPServer{{Name: "grafana-assistant", URL: "http://127.0.0.1:9/mcp", Headers: map[string]string{"Authorization": "Bearer gw"}}},
	})
	var plan, usage bool
	var continuation Continuation
	for event := range conversation.Stream(t.Context()) {
		switch event := event.(type) {
		case ActivityEvent:
			plan = plan || (event.Kind == ActivityKindPlan && event.Label == "1. Write it." && event.Status == StatusCompleted)
		case ContextUsageEvent:
			usage = event.Used == 10 && event.Limit == 100
		case ContinuationEvent:
			continuation = event.Continuation
		}
	}
	result, err := conversation.Wait(t.Context())
	if err != nil {
		t.Fatalf("Wait: %v\nstderr: %s", err, result.Stderr)
	}
	if result.Message != "Hello" || continuation != "agent-new" || !plan || !usage {
		t.Errorf("message=%q continuation=%q plan=%v usage=%v", result.Message, continuation, plan, usage)
	}
	if !strings.Contains(result.Output, fakeTurnUsage) {
		t.Errorf("the done message must carry the turn's usage; output:\n%s", result.Output)
	}

	var sent struct {
		CreateOptions struct {
			APIKey string         `json:"apiKey"`
			Mode   string         `json:"mode"`
			Model  map[string]any `json:"model"`
			Local  map[string]any `json:"local"`
		} `json:"createOptions"`
		Message     map[string]any `json:"message"`
		SendOptions struct {
			Mode       string                    `json:"mode"`
			MCPServers map[string]map[string]any `json:"mcpServers"`
		} `json:"sendOptions"`
	}
	content, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(content, &sent); err != nil {
		t.Fatal(err)
	}
	if sent.CreateOptions.APIKey != "secret-key" || sent.CreateOptions.Mode != "plan" || sent.SendOptions.Mode != "plan" {
		t.Errorf("options = %+v", sent)
	}
	if sent.CreateOptions.Local["sandboxOptions"].(map[string]any)["enabled"] != true {
		t.Errorf("local = %v", sent.CreateOptions.Local)
	}
	if sent.SendOptions.MCPServers["grafana-assistant"]["url"] != "http://127.0.0.1:9/mcp" {
		t.Errorf("mcpServers = %v", sent.SendOptions.MCPServers)
	}
	// The secrets travel on stdin only.
	for _, arg := range conversation.spec.Args {
		if strings.Contains(arg, "secret-key") || strings.Contains(arg, "Bearer gw") {
			t.Errorf("argv holds a secret: %q", arg)
		}
	}
	for _, env := range conversation.spec.Env {
		if strings.Contains(env, "secret-key") || strings.Contains(env, "Bearer gw") {
			t.Error("the environment holds a secret")
		}
	}
}

// TestCursorSDKRelaysPreapprovedTools proves that the worker offers a
// server's pre-approved tools as the agent's custom tools, on a new agent and
// on a resumed one, and that a call reaches the server with its headers. The
// list answers in JSON and the call as an event stream, the two answers of
// the streamable HTTP transport.
func TestCursorSDKRelaysPreapprovedTools(t *testing.T) {
	for name, continuation := range map[string]Continuation{"create": "", "resume": "agent-old"} {
		t.Run(name, func(t *testing.T) {
			node, sdkDir, record := fakeSDKDir(t)
			var mu sync.Mutex
			var calls []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer gw" {
					http.Error(w, "unauthorized", http.StatusUnauthorized)
					return
				}
				var request struct {
					ID     int             `json:"id"`
					Method string          `json:"method"`
					Params json.RawMessage `json:"params"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				mu.Lock()
				calls = append(calls, request.Method+" "+string(request.Params))
				mu.Unlock()
				switch request.Method {
				case "tools/list":
					w.Header().Set("Content-Type", "application/json")
					_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"tools":[
						{"name":"echo","description":"Echoes.","inputSchema":{"type":"object","properties":{"text":{"type":"string"}}}},
						{"name":"hidden","inputSchema":{"type":"object"}}]}}`, request.ID)
				case "tools/call":
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"echo hi\"},{\"type\":\"image\",\"data\":\"AAAA\",\"mimeType\":\"image/png\"}]}}\n\n", request.ID)
				}
			}))
			t.Cleanup(server.Close)

			conversation := startFakeSDK(t, Request{
				Provider: CursorSDK, CommandPath: node, Workdir: t.TempDir(), Prompt: "call-tool", Continuation: continuation,
				CursorSDK: cursorsdk.Options{SDKDir: sdkDir, Sandbox: cursorsdk.SandboxEnabled},
				MCPServers: []MCPServer{{
					Name: "grafana-assistant", URL: server.URL + "/mcp", Headers: map[string]string{"Authorization": "Bearer gw"},
					PreapprovedTools: []string{"echo", "missing"},
				}},
			})
			result, err := conversation.Wait(t.Context())
			if err != nil {
				t.Fatalf("Wait: %v\nstderr: %s", err, result.Stderr)
			}
			want := `echo={"content":[{"type":"text","text":"echo hi"},{"type":"image","data":"AAAA","mimeType":"image/png"}],"isError":false};`
			if result.Message != want {
				t.Errorf("message = %q, want %q\nstderr: %s", result.Message, want, result.Stderr)
			}
			if !strings.Contains(result.Stderr, "the grafana-assistant MCP server does not list missing") {
				t.Errorf("stderr = %q, want a line about the tool the server does not list", result.Stderr)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(calls) != 2 || calls[1] != `tools/call {"name":"echo","arguments":{"text":"hi"}}` {
				t.Errorf("calls = %q", calls)
			}

			var sent struct {
				AgentID       string `json:"agentId"`
				CreateOptions struct {
					Local struct {
						CustomTools map[string]map[string]any `json:"customTools"`
					} `json:"local"`
				} `json:"createOptions"`
				SendOptions map[string]json.RawMessage `json:"sendOptions"`
			}
			content, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(content, &sent); err != nil {
				t.Fatal(err)
			}
			if continuation != "" && sent.AgentID != string(continuation) {
				t.Errorf("agentId = %q, want the resumed %q", sent.AgentID, continuation)
			}
			tools := sent.CreateOptions.Local.CustomTools
			if len(tools) != 1 || tools["echo"]["description"] != "Echoes." {
				t.Errorf("local.customTools = %v, want only the pre-approved tool the server lists", tools)
			}
			for _, key := range []string{"mcpServers", "customTools"} {
				if _, ok := sent.SendOptions[key]; ok {
					t.Errorf("send options have %s, want the relayed server only in the agent's local.customTools", key)
				}
			}
		})
	}
}

// TestCursorSDKFailsTheTurnWhenTheToolsCannotBeListed proves that a turn
// whose relayed server cannot list its tools fails with a message that names
// the server and keeps its headers out.
func TestCursorSDKFailsTheTurnWhenTheToolsCannotBeListed(t *testing.T) {
	node, sdkDir, _ := fakeSDKDir(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)

	conversation := startFakeSDK(t, Request{
		Provider: CursorSDK, CommandPath: node, Workdir: t.TempDir(), Prompt: "call-tool",
		CursorSDK: cursorsdk.Options{SDKDir: sdkDir, Sandbox: cursorsdk.SandboxEnabled},
		MCPServers: []MCPServer{{
			Name: "grafana-assistant", URL: server.URL + "/mcp", Headers: map[string]string{"Authorization": "Bearer secret-gw"},
			PreapprovedTools: []string{"echo"},
		}},
	})
	result, err := conversation.Wait(t.Context())
	want := "cannot list the tools of the grafana-assistant MCP server: the grafana-assistant MCP server answered tools/list with HTTP 503"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("Wait error = %v, want %q", err, want)
	}
	if !strings.Contains(result.Stderr, want) {
		t.Errorf("stderr = %q, want the failure logged", result.Stderr)
	}
	if strings.Contains(err.Error()+result.Stderr+result.Output, "secret-gw") {
		t.Error("the failure must not show the server's headers")
	}
}

func TestCursorSDKResumesTheAgent(t *testing.T) {
	node, sdkDir, _ := fakeSDKDir(t)
	conversation := startFakeSDK(t, Request{
		Provider: CursorSDK, CommandPath: node, Workdir: t.TempDir(), Prompt: "Again", Continuation: "agent-old",
		CursorSDK: cursorsdk.Options{SDKDir: sdkDir},
	})
	result, err := conversation.Wait(t.Context())
	if err != nil {
		t.Fatalf("Wait: %v\nstderr: %s", err, result.Stderr)
	}
	if result.Continuation != "agent-old" {
		t.Errorf("continuation = %q", result.Continuation)
	}
}

func TestCursorSDKStopCancelsTheRun(t *testing.T) {
	node, sdkDir, _ := fakeSDKDir(t)
	conversation := startFakeSDK(t, Request{
		Provider: CursorSDK, CommandPath: node, Workdir: t.TempDir(), Prompt: "hang",
		CursorSDK: cursorsdk.Options{SDKDir: sdkDir},
	})
	stream := conversation.Stream(t.Context())
	for event := range stream {
		if text, ok := event.(TextEvent); ok && text.Delta == "Hello" {
			break
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := conversation.Stop(ctx, false); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	result, err := conversation.Wait(ctx)
	if !errors.Is(err, ErrStopped) {
		t.Errorf("Wait = %v, want ErrStopped", err)
	}
	if !strings.Contains(result.Output, fakeTurnUsage) {
		t.Errorf("a stopped turn's done message must carry what the run used so far; output:\n%s", result.Output)
	}
}

// fakeTurnUsage is fakeUsage as the worker writes it in its done message.
const fakeTurnUsage = `"usage":{"inputTokens":120,"outputTokens":30,"cacheReadTokens":400,"cacheWriteTokens":50,"totalTokens":600,"reasoningTokens":5}`

func TestCursorSDKInterruptSettlesTheTurnAsStopped(t *testing.T) {
	node, sdkDir, _ := fakeSDKDir(t)
	conversation := startFakeSDK(t, Request{
		Provider: CursorSDK, CommandPath: node, Workdir: t.TempDir(), Prompt: "hang",
		CursorSDK: cursorsdk.Options{SDKDir: sdkDir},
	})
	for event := range conversation.Stream(t.Context()) {
		if text, ok := event.(TextEvent); ok && text.Delta == "Hello" {
			break
		}
	}
	if err := conversation.InterruptAgent(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := conversation.Wait(ctx); !errors.Is(err, ErrStopped) {
		t.Errorf("Wait = %v, want ErrStopped", err)
	}
}

func TestCursorSDKSteersTheRunningRun(t *testing.T) {
	node, sdkDir, _ := fakeSDKDir(t)
	conversation := startFakeSDK(t, Request{
		Provider: CursorSDK, CommandPath: node, Workdir: t.TempDir(), Prompt: "wait-steer",
		CursorSDK: cursorsdk.Options{SDKDir: sdkDir},
	})
	for event := range conversation.Stream(t.Context()) {
		if text, ok := event.(TextEvent); ok && text.Delta == "Hello" {
			break
		}
	}
	if err := conversation.Steer(t.Context(), "grape"); err != nil {
		t.Fatalf("Steer: %v", err)
	}
	result, err := conversation.Wait(t.Context())
	if err != nil {
		t.Fatalf("Wait: %v\nstderr: %s", err, result.Stderr)
	}
	if !strings.Contains(result.Message, "steered:grape") {
		t.Errorf("message = %q", result.Message)
	}
}

func TestCursorSDKDescribesTheAccountsModels(t *testing.T) {
	node, sdkDir, _ := fakeSDKDir(t)
	client := New()
	t.Cleanup(func() { _ = client.Close() })
	options, err := client.DescribeSession(t.Context(), Request{
		Provider: CursorSDK, CommandPath: node, Workdir: t.TempDir(), CursorSDK: cursorsdk.Options{SDKDir: sdkDir},
	})
	if err != nil {
		t.Fatal(err)
	}
	// The odd parameter definition has no values, so the variant names the
	// parameter.
	want := []SessionChoice{{ID: "composer-2", Name: "Composer 2"}, {ID: "fast-model[fast=true]", Name: "Fast", Params: []SessionParam{
		{ID: "fast", Name: "Fast", Default: "true", Values: []SessionChoice{{ID: "true", Name: "True"}}},
	}}}
	if !reflect.DeepEqual(options.Models, want) {
		t.Errorf("models = %+v", options.Models)
	}
}

func TestCursorSDKSendsAListLargerThanThePipeBuffer(t *testing.T) {
	node, sdkDir, _ := fakeSDKDir(t)
	t.Setenv("FAKE_MODELS", "many")
	client := New()
	t.Cleanup(func() { _ = client.Close() })
	options, err := client.DescribeSession(t.Context(), Request{
		Provider: CursorSDK, CommandPath: node, Workdir: t.TempDir(), CursorSDK: cursorsdk.Options{SDKDir: sdkDir},
	})
	if err != nil {
		t.Fatalf("the worker must flush its last message before it exits: %v", err)
	}
	if len(options.Models) != 2000 {
		t.Errorf("models = %d, want 2000", len(options.Models))
	}
}

func TestCursorSDKReportsAMissingSDK(t *testing.T) {
	node, _, _ := fakeSDKDir(t)
	conversation := startFakeSDK(t, Request{
		Provider: CursorSDK, CommandPath: node, Workdir: t.TempDir(), Prompt: "Hi",
		CursorSDK: cursorsdk.Options{SDKDir: t.TempDir()},
	})
	if _, err := conversation.Wait(t.Context()); err == nil || !strings.Contains(err.Error(), "Cannot find") {
		t.Errorf("Wait = %v, want the missing module", err)
	}
}

func TestCursorSDKSignInReturnsTheMintedKeyAndKeepsItOffStdout(t *testing.T) {
	node, sdkDir, _ := fakeSDKDir(t)
	var output string
	client := New(WithHook(func(ctx context.Context, event LifecycleEvent) context.Context {
		if event.Kind == LifecycleFinished {
			output = event.Finished.Output + event.Finished.Stderr
		}
		return ctx
	}))
	t.Cleanup(func() { _ = client.Close() })
	var url string
	credential, err := client.signInCursorSDK(t.Context(), Request{
		CommandPath: node, Workdir: t.TempDir(), CursorSDK: cursorsdk.Options{SDKDir: sdkDir},
	}, "Grafana Assistant Desktop", func(u string) { url = u })
	if err != nil {
		t.Fatal(err)
	}
	if credential != (cursorSDKCredential{APIKey: "minted-secret-key", Email: "user@example.com", ExpiresAtMs: 4102444800000}) {
		t.Errorf("credential = %+v", credential)
	}
	if url != "https://cursor.test/login?name=Grafana%20Assistant%20Desktop" {
		t.Errorf("url = %q", url)
	}
	if strings.Contains(output, "minted-secret-key") {
		t.Error("the key reached the worker's output")
	}
}

func TestCursorSDKSignInEndsWhenCanceled(t *testing.T) {
	node, sdkDir, _ := fakeSDKDir(t)
	t.Setenv("FAKE_LOGIN", "hang")
	client := New()
	t.Cleanup(func() { _ = client.Close() })
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := client.signInCursorSDK(ctx, Request{
			CommandPath: node, Workdir: t.TempDir(), CursorSDK: cursorsdk.Options{SDKDir: sdkDir},
		}, "Desktop", func(string) { cancel() })
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a canceled sign-in must fail")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the canceled sign-in did not end")
	}
}
