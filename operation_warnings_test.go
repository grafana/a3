package a3

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/grafana/a3/pkg/codex"
	"github.com/grafana/a3/pkg/cursorsdk"
	"github.com/grafana/a3/pkg/opencode"
	"github.com/grafana/a3/pkg/pi"
)

// TestOperationACPHelper stands in for an ACP executable. It records every
// request so tests can prove authentication never creates a session or prompts.
func TestOperationACPHelper(t *testing.T) {
	path := os.Getenv("A3_OPERATION_ACP_RECORD")
	if path == "" {
		return
	}
	record, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := record.Close(); err != nil {
			t.Error(err)
		}
	}()
	options := `[{"type":"select","id":"model","name":"Model","category":"model","currentValue":"one","options":[{"value":"one","name":"One"},{"value":"two","name":"Two"}]},{"type":"select","id":"thinking","name":"Thinking","category":"thought_level","currentValue":"high","options":[{"value":"high","name":"High"}]}]`
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var message struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &message); err != nil {
			t.Fatal(err)
		}
		if _, err := fmt.Fprintln(record, scanner.Text()); err != nil {
			t.Fatal(err)
		}
		result := `{}`
		switch message.Method {
		case "initialize":
			result = `{"protocolVersion":1,"agentCapabilities":{"auth":{"logout":{}},"mcpCapabilities":{"http":true}},"authMethods":[{"id":"test-login","name":"Test"}]}`
		case "session/new":
			result = `{"sessionId":"empty-session","configOptions":` + options + `,"modes":{"currentModeId":"auto","availableModes":[{"id":"auto","name":"Auto"}]}}`
		case "session/set_config_option":
			result = `{"configOptions":` + options + `}`
		case "authenticate", "logout", "session/set_mode":
		default:
			t.Fatalf("unexpected method %q", message.Method)
		}
		if _, err := fmt.Printf("{\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":%s}\n", message.ID, result); err != nil {
			t.Fatal(err)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
}

func operationACPRequest(t *testing.T) (Request, string) {
	t.Helper()
	dir := t.TempDir()
	record := filepath.Join(dir, "requests.jsonl")
	return Request{Provider: Cursor, CommandPath: os.Args[0], Workdir: dir,
		ExtraArgs: []string{"-test.run=^TestOperationACPHelper$"}, Env: []string{"A3_OPERATION_ACP_RECORD=" + record}}, record
}

func runTestOperation(t *testing.T, client *Client, operation string, req Request) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	switch operation {
	case "SignIn":
		_, err := client.SignIn(ctx, req, AuthenticationOptions{Method: "test-login"})
		return err
	case "SignOut":
		return client.SignOut(ctx, req)
	case "DescribeSession":
		options, err := client.DescribeSession(ctx, req)
		if err == nil && len(options.Models) == 0 {
			t.Error("missing described models")
		}
		return err
	default:
		t.Fatalf("unknown test operation %q", operation)
		return nil
	}
}

func addIgnoredOperationFields(req *Request) []string {
	req.Prompt = "private-prompt"
	req.Continuation = "private-session"
	req.Images = []Image{{Path: "/private/not-read.png", MediaType: "invalid/private"}}
	req.Attachments = []Attachment{{Path: "/private/not-read.pdf"}}
	req.GroupQuestions, req.FollowSubagents = true, true
	req.OpenCode = opencode.Options{RewindAfterMessage: "private-rewind"}
	req.CursorSDK.Summarize = true
	req.Codex.ForkOnBusy, req.Codex.Compact = true, true
	req.Codex.CollaborationMode, req.Codex.RevertBeforeTurn = "private-mode", "private-turn"
	req.Pi = pi.Options{Compact: true, CompactInstructions: "private-summary", ForkBefore: "private-entry", NavigateTo: "private-leaf", NavigateCommand: "private-command", SetModel: "private-model", ThinkingLevel: "private-level", ReadTurnEntries: true}
	return []string{"Attachments", "Codex.CollaborationMode", "Codex.Compact", "Codex.ForkOnBusy", "Codex.RevertBeforeTurn", "CursorSDK.Summarize", "FollowSubagents", "GroupQuestions", "Images", "OpenCode.RewindAfterMessage", "Pi.Compact", "Pi.CompactInstructions", "Pi.ForkBefore", "Pi.NavigateCommand", "Pi.NavigateTo", "Pi.ReadTurnEntries", "Pi.SetModel", "Pi.ThinkingLevel", "Prompt", "Continuation"}
}

func TestOperationWarningsCustomHandler(t *testing.T) {
	for _, operation := range []string{"SignIn", "DescribeSession", "SignOut"} {
		t.Run(operation, func(t *testing.T) {
			req, record := operationACPRequest(t)
			want := addIgnoredOperationFields(&req)
			if operation != "DescribeSession" {
				req.Model, req.SessionMode, req.ThoughtLevel = "private-model", "private-mode", "private-level"
				want = append(want, "Model", "SessionMode", "ThoughtLevel")
			}
			slices.Sort(want)
			original := req
			calls := 0
			client := New(WithWarningHandler(func(op string, fields []string) {
				calls++
				if op != operation || !reflect.DeepEqual(fields, want) {
					t.Errorf("warning = %q %v, want %q %v", op, fields, operation, want)
				}
			}))
			t.Cleanup(func() {
				if err := client.Close(); err != nil {
					t.Error(err)
				}
			})
			err := runTestOperation(t, client, operation, req)
			if calls != 1 {
				t.Errorf("warning calls = %d, want 1", calls)
			}
			if err != nil {
				t.Fatalf("operation: %v", err)
			}
			if !reflect.DeepEqual(req, original) {
				t.Error("caller request changed")
			}
			data, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), "private-") || strings.Contains(string(data), "session/prompt") {
				t.Errorf("ignored content reached provider: %s", data)
			}
			hasSession := strings.Contains(string(data), "session/new")
			if hasSession != (operation == "DescribeSession") {
				t.Errorf("unexpected session creation: %s", data)
			}
		})
	}
}

func TestOperationWarningsDefaultLogging(t *testing.T) {
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })
	for _, operation := range []string{"SignIn", "DescribeSession", "SignOut"} {
		for _, mode := range []string{"default", "nil", "noop", "clean"} {
			t.Run(operation+"/"+mode, func(t *testing.T) {
				var output bytes.Buffer
				slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
				req, _ := operationACPRequest(t)
				if mode != "clean" {
					req.Images = []Image{{Path: "/private/not-read.png"}}
					req.Prompt = "private-prompt"
				}
				var opts []Option
				if mode == "nil" {
					opts = append(opts, WithWarningHandler(func(string, []string) {}), WithWarningHandler(nil))
				}
				if mode == "noop" {
					opts = append(opts, WithWarningHandler(func(string, []string) {}))
				}
				client := New(opts...)
				t.Cleanup(func() {
					if err := client.Close(); err != nil {
						t.Error(err)
					}
				})
				err := runTestOperation(t, client, operation, req)
				if mode == "noop" || mode == "clean" {
					if output.Len() != 0 {
						t.Errorf("unexpected log: %s", output.String())
					}
				} else {
					var entry map[string]any
					if decodeErr := json.Unmarshal(bytes.TrimSpace(output.Bytes()), &entry); decodeErr != nil {
						t.Errorf("expected one warning record, got %q: %v", output.String(), decodeErr)
					}
					if entry["level"] != "WARN" || entry["operation"] != operation || !reflect.DeepEqual(entry["fields"], []any{"Images", "Prompt"}) {
						t.Errorf("warning record: %v", entry)
					}
					for key := range entry {
						if key != "time" && key != "level" && key != "msg" && key != "operation" && key != "fields" {
							t.Errorf("unexpected logged attribute %q", key)
						}
					}
					if strings.Contains(output.String(), "private") {
						t.Error("warning exposed request values")
					}
				}
				if err != nil {
					t.Fatalf("operation: %v", err)
				}
			})
		}
	}
}

func TestOperationWarningsCursorSDK(t *testing.T) {
	node, dir, _ := fakeSDKDir(t)
	for _, operation := range []string{"SignIn", "DescribeSession"} {
		t.Run(operation, func(t *testing.T) {
			req := Request{Provider: CursorSDK, CommandPath: node, CursorSDK: cursorsdk.Options{SDKDir: dir}}
			want := addIgnoredOperationFields(&req)
			req.Model, req.SessionMode, req.ThoughtLevel = "private-model", "private-mode", "private-level"
			want = append(want, "Model", "SessionMode", "ThoughtLevel")
			slices.Sort(want)
			calls := 0
			client := New(WithWarningHandler(func(op string, fields []string) {
				calls++
				if op != operation || !reflect.DeepEqual(fields, want) {
					t.Errorf("warning = %q %v, want %v", op, fields, want)
				}
			}))
			t.Cleanup(func() {
				if err := client.Close(); err != nil {
					t.Error(err)
				}
			})
			if err := runTestOperation(t, client, operation, req); err != nil {
				t.Error(err)
			}
			if calls != 1 {
				t.Errorf("warning calls = %d, want 1", calls)
			}
		})
	}
}

func TestOperationWarningsRetainValidation(t *testing.T) {
	tests := []struct {
		name   string
		change func(*Request)
		want   string
	}{
		{"sandbox", func(r *Request) { r.Codex.Sandbox = codex.SandboxReadOnly }, "sandbox is only supported"},
		{"approval", func(r *Request) { r.Codex.ApprovalPolicy = codex.ApprovalNever }, "approval settings are only supported"},
		{"permission", func(r *Request) { r.PermissionAutoreply = "invalid" }, "invalid permission autoreply"},
		{"MCP", func(r *Request) { r.MCPServers = []MCPServer{{}} }, "MCP"},
		{"workspace", func(r *Request) { r.AdditionalDirectories = []string{"relative"} }, "not an absolute path"},
		{"arguments", func(r *Request) { r.ExtraArgs = []string{"--resume=private"} }, "managed by a3"},
		{"history", func(r *Request) { r.EventHistoryLimit = -1 }, "history limit"},
	}
	for _, operation := range []string{"SignIn", "DescribeSession", "SignOut"} {
		for _, test := range tests {
			t.Run(operation+"/"+test.name, func(t *testing.T) {
				req := Request{Provider: Cursor, CommandPath: "/must-not-launch"}
				test.change(&req)
				client := New()
				t.Cleanup(func() {
					if err := client.Close(); err != nil {
						t.Error(err)
					}
				})
				err := runTestOperation(t, client, operation, req)
				if err == nil || !strings.Contains(err.Error(), test.want) {
					t.Errorf("error = %v, want %q", err, test.want)
				}
			})
		}
	}
}

func TestOperationWarningsRetainACPDiscoveryChoices(t *testing.T) {
	req, record := operationACPRequest(t)
	req.Model, req.SessionMode, req.ThoughtLevel = "two", "auto", "high"
	client := New(WithWarningHandler(func(op string, fields []string) { t.Errorf("unexpected warning: %s %v", op, fields) }))
	t.Cleanup(func() {
		if err := client.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := runTestOperation(t, client, "DescribeSession", req); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"session/set_config_option", "two", "high", "session/set_mode", "auto"} {
		if !strings.Contains(string(data), value) {
			t.Errorf("missing discovery choice %q: %s", value, data)
		}
	}
}
