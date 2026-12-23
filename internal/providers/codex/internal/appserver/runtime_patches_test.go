// Tests for the Grafana-local patches to the Codex app-server runtime: ephemeral
// threads, MCP elicitation auto-decline, reasoning blocks, context usage and images.
// Not in upstream github.com/grafana/a3.
package codexapp

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/grafana/a3/internal/providers"
)

func TestEphemeralThreadStart(t *testing.T) {
	var stdin bytes.Buffer
	runtime := New(&stdin, Config{Ephemeral: true}, Callbacks{})
	if err := runtime.Start(); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	runtime.HandleLine(`{"jsonrpc":"2.0","id":1,"result":{}}`)

	lines := strings.Split(strings.TrimSpace(stdin.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("got %d protocol messages, want 3: %q", len(lines), stdin.String())
	}
	var request struct {
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	if err := json.Unmarshal([]byte(lines[2]), &request); err != nil {
		t.Fatalf("decode thread/start: %v", err)
	}
	if request.Method != "thread/start" {
		t.Fatalf("method = %q, want thread/start", request.Method)
	}
	if ephemeral, ok := request.Params["ephemeral"].(bool); !ok || !ephemeral {
		t.Fatalf("ephemeral = %#v, want true", request.Params["ephemeral"])
	}
}

func TestPersistentThreadStartOmitsEphemeral(t *testing.T) {
	var stdin bytes.Buffer
	runtime := New(&stdin, Config{}, Callbacks{})
	if err := runtime.Start(); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	runtime.HandleLine(`{"jsonrpc":"2.0","id":1,"result":{}}`)

	lines := strings.Split(strings.TrimSpace(stdin.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("got %d protocol messages, want 3: %q", len(lines), stdin.String())
	}
	var request struct {
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	if err := json.Unmarshal([]byte(lines[2]), &request); err != nil {
		t.Fatalf("decode thread/start: %v", err)
	}
	if _, ok := request.Params["ephemeral"]; ok {
		t.Fatalf("ephemeral param present for persistent thread: %#v", request.Params)
	}
}

func TestEphemeralThreadCannotResume(t *testing.T) {
	runtime := New(&bytes.Buffer{}, Config{
		Conversation: "thread-1",
		Ephemeral:    true,
	}, Callbacks{})
	if err := runtime.Start(); err == nil {
		t.Fatal("Start() error = nil, want an ephemeral resume error")
	}
}

func TestEphemeralThreadDoesNotCaptureConversation(t *testing.T) {
	captured := make([]string, 0, 2)
	runtime := New(&bytes.Buffer{}, Config{Ephemeral: true}, Callbacks{
		Conversation: func(id string) error {
			captured = append(captured, id)
			return nil
		},
	})

	runtime.HandleLine(`{"jsonrpc":"2.0","method":"thread/started","params":{"thread":{"id":"thread-1"}}}`)
	runtime.HandleLine(`{"jsonrpc":"2.0","id":2,"result":{"thread":{"id":"thread-1"}}}`)

	if len(captured) != 0 {
		t.Fatalf("captured conversations = %v, want none", captured)
	}
}

func TestPersistentThreadCapturesConversation(t *testing.T) {
	captured := make([]string, 0, 2)
	runtime := New(&bytes.Buffer{}, Config{}, Callbacks{
		Conversation: func(id string) error {
			captured = append(captured, id)
			return nil
		},
	})

	runtime.HandleLine(`{"jsonrpc":"2.0","id":2,"result":{"thread":{"id":"response-thread"}}}`)

	if len(captured) != 1 || captured[0] != "response-thread" {
		t.Fatalf("captured conversations = %v, want [response-thread]", captured)
	}
}

// A run with no one to ask cancels an elicitation: Codex saves no refusal for a
// cancel, as it does for a decline.
func TestAnMCPElicitationWithNoOneToAskIsCancelled(t *testing.T) {
	var stdin bytes.Buffer
	var runtimeErr error
	runtime := New(&stdin, Config{}, Callbacks{
		Error: func(err error) {
			runtimeErr = err
		},
	})

	runtime.HandleLine(`{"id":17,"method":"mcpServer/elicitation/request","params":{"serverName":"watcher","threadId":"thread-1","turnId":"turn-1","mode":"form","message":"Need input","requestedSchema":{"type":"object"}}}`)

	if runtimeErr != nil {
		t.Fatalf("HandleLine() error = %v", runtimeErr)
	}
	var response struct {
		ID     int `json:"id"`
		Result struct {
			Action string `json:"action"`
		} `json:"result"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(stdin.Bytes()), &response); err != nil {
		t.Fatalf("decode elicitation response: %v", err)
	}
	if response.ID != 17 {
		t.Fatalf("response id = %d, want 17", response.ID)
	}
	if response.Result.Action != "cancel" {
		t.Fatalf("response action = %q, want cancel", response.Result.Action)
	}
}

func TestUnknownServerRequestFailsClosed(t *testing.T) {
	var stdin bytes.Buffer
	var runtimeErr error
	runtime := New(&stdin, Config{}, Callbacks{
		Error: func(err error) {
			runtimeErr = err
		},
	})

	runtime.HandleLine(`{"id":"request-1","method":"future/request","params":{}}`)

	if runtimeErr == nil || !strings.Contains(runtimeErr.Error(), `"future/request"`) {
		t.Fatalf("HandleLine() error = %v, want unsupported future request", runtimeErr)
	}
	if stdin.Len() != 0 {
		t.Fatalf("unexpected response to unsupported request: %q", stdin.String())
	}
}

func TestThreadOverridesTravelInThreadStartAndResume(t *testing.T) {
	for _, conversation := range []string{"", "thread-1"} {
		var stdin bytes.Buffer
		runtime := New(&stdin, Config{
			Conversation:          conversation,
			Config:                map[string]any{"mcp_servers.grafana-assistant": map[string]any{"url": "http://127.0.0.1:1/mcp"}},
			DeveloperInstructions: "Assistant section",
		}, Callbacks{})
		if err := runtime.Start(); err != nil {
			t.Fatalf("Start() error = %v", err)
		}
		runtime.HandleLine(`{"jsonrpc":"2.0","id":1,"result":{}}`)

		lines := strings.Split(strings.TrimSpace(stdin.String()), "\n")
		var request struct {
			Method string `json:"method"`
			Params struct {
				Config                map[string]map[string]string `json:"config"`
				DeveloperInstructions string                       `json:"developerInstructions"`
			} `json:"params"`
		}
		if err := json.Unmarshal([]byte(lines[len(lines)-1]), &request); err != nil {
			t.Fatalf("decode %s: %v", lines[len(lines)-1], err)
		}
		if got := request.Params.Config["mcp_servers.grafana-assistant"]["url"]; got != "http://127.0.0.1:1/mcp" {
			t.Fatalf("%s config url = %q", request.Method, got)
		}
		if request.Params.DeveloperInstructions != "Assistant section" {
			t.Fatalf("%s developerInstructions = %q", request.Method, request.Params.DeveloperInstructions)
		}
	}
}

func TestEachReasoningSectionIsItsOwnBlock(t *testing.T) {
	var got []Text
	runtime := New(&bytes.Buffer{}, Config{}, Callbacks{Reasoning: func(event Text) { got = append(got, event) }})
	for _, line := range []string{
		`{"jsonrpc":"2.0","method":"item/reasoning/summaryTextDelta","params":{"threadId":"t","itemId":"rs_1","summaryIndex":0,"delta":"Plan"}}`,
		`{"jsonrpc":"2.0","method":"item/reasoning/summaryTextDelta","params":{"threadId":"t","itemId":"rs_1","summaryIndex":1,"delta":"Check"}}`,
		`{"jsonrpc":"2.0","method":"item/reasoning/textDelta","params":{"threadId":"t","itemId":"rs_1","contentIndex":0,"delta":"raw"}}`,
	} {
		runtime.HandleLine(line)
	}
	var ids []string
	for _, event := range got {
		ids = append(ids, event.ID+"="+event.Delta)
	}
	want := "rs_1:summary:0=Plan rs_1:summary:1=Check rs_1:content:0=raw"
	if strings.Join(ids, " ") != want {
		t.Fatalf("reasoning = %q, want %q", strings.Join(ids, " "), want)
	}
}

func TestCommentaryEndsItsText(t *testing.T) {
	var ended []string
	runtime := New(&bytes.Buffer{}, Config{}, Callbacks{TextEnd: func(event Text) { ended = append(ended, event.ID) }})
	for _, line := range []string{
		`{"jsonrpc":"2.0","method":"item/started","params":{"threadId":"t","item":{"id":"m1","type":"agentMessage","text":"","phase":"commentary"}}}`,
		`{"jsonrpc":"2.0","method":"item/completed","params":{"threadId":"t","item":{"id":"m1","type":"agentMessage","text":"I will look.","phase":"commentary"}}}`,
		`{"jsonrpc":"2.0","method":"item/completed","params":{"threadId":"t","item":{"id":"m2","type":"agentMessage","text":"Part.","phase":"partial_answer"}}}`,
		`{"jsonrpc":"2.0","method":"item/completed","params":{"threadId":"t","item":{"id":"m3","type":"agentMessage","text":"Done.","phase":"final_answer"}}}`,
		`{"jsonrpc":"2.0","method":"item/completed","params":{"threadId":"t","item":{"id":"m4","type":"agentMessage","text":"Legacy."}}}`,
	} {
		runtime.HandleLine(line)
	}
	if got := strings.Join(ended, " "); got != "m1 m2" {
		t.Fatalf("ended = %q, want only the commentary and partial answer", got)
	}
}

func TestTokenUsageReportsTheContextWindow(t *testing.T) {
	var got []providers.ContextUsage
	runtime := New(&bytes.Buffer{}, Config{}, Callbacks{ContextUsage: func(usage providers.ContextUsage) { got = append(got, usage) }})
	runtime.HandleLine(`{"jsonrpc":"2.0","method":"thread/tokenUsage/updated","params":{"threadId":"","turnId":"t1","tokenUsage":{` +
		`"last":{"inputTokens":12000,"cachedInputTokens":8000,"outputTokens":300,"reasoningOutputTokens":100,"totalTokens":12300},` +
		`"total":{"inputTokens":50000,"cachedInputTokens":0,"outputTokens":900,"reasoningOutputTokens":0,"totalTokens":50900},"modelContextWindow":272000}}}`)
	if len(got) != 1 || got[0].Used != 12300 || got[0].Input != 12000 || got[0].Limit != 272000 {
		t.Fatalf("context usage = %+v, want the last call's tokens and the window", got)
	}
}

func TestCompactSendsThreadCompactStartAndEndsWhenCompacted(t *testing.T) {
	var stdin bytes.Buffer
	var completion Completion
	runtime := New(&stdin, Config{Conversation: "thread-1", Compact: true}, Callbacks{
		Complete: func(done Completion) { completion = done },
	})
	if err := runtime.Start(); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	runtime.HandleLine(`{"jsonrpc":"2.0","id":1,"result":{}}`)
	runtime.HandleLine(`{"jsonrpc":"2.0","id":2,"result":{"thread":{"id":"thread-1"}}}`)

	lines := strings.Split(strings.TrimSpace(stdin.String()), "\n")
	var request struct {
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &request); err != nil {
		t.Fatalf("decode the last request: %v", err)
	}
	if request.Method != "thread/compact/start" || request.Params["threadId"] != "thread-1" {
		t.Fatalf("last request = %s %v, want thread/compact/start for thread-1", request.Method, request.Params)
	}
	runtime.HandleLine(`{"jsonrpc":"2.0","id":3,"result":{}}`)
	if completion.Status != "" {
		t.Fatalf("completed before Codex reported the compaction: %+v", completion)
	}
	runtime.HandleLine(`{"jsonrpc":"2.0","method":"thread/compacted","params":{"threadId":"thread-1"}}`)
	if completion.Status != "completed" || completion.Err != nil {
		t.Fatalf("completion = %+v, want completed", completion)
	}
}

func TestCompactNeedsAThread(t *testing.T) {
	if err := New(&bytes.Buffer{}, Config{Compact: true}, Callbacks{}).Start(); err == nil {
		t.Fatal("Start() error = nil, want an error without a thread")
	}
}

func TestImagesFollowTheTextInTurnStart(t *testing.T) {
	var stdin bytes.Buffer
	runtime := New(&stdin, Config{Prompt: "What is this?", ImagePaths: []string{"/chat/attachments/a.png"}}, Callbacks{})
	if err := runtime.Start(); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	runtime.HandleLine(`{"jsonrpc":"2.0","id":1,"result":{}}`)
	runtime.HandleLine(`{"jsonrpc":"2.0","id":2,"result":{"thread":{"id":"thread-1"}}}`)

	lines := strings.Split(strings.TrimSpace(stdin.String()), "\n")
	var request struct {
		Method string `json:"method"`
		Params struct {
			Input []map[string]string `json:"input"`
		} `json:"params"`
	}
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &request); err != nil {
		t.Fatalf("decode the last request: %v", err)
	}
	want := []map[string]string{
		{"type": "text", "text": "What is this?"},
		{"type": "localImage", "path": "/chat/attachments/a.png"},
	}
	if request.Method != "turn/start" || !reflect.DeepEqual(request.Params.Input, want) {
		t.Fatalf("last request = %s %v, want turn/start with %v", request.Method, request.Params.Input, want)
	}
}

func TestSkillsFollowTheTextInTurnStart(t *testing.T) {
	var stdin bytes.Buffer
	runtime := New(&stdin, Config{Prompt: "$pdf make it smaller", Skills: []Skill{{Name: "pdf", Path: "/h/skills/pdf/SKILL.md"}}}, Callbacks{})
	if err := runtime.Start(); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	runtime.HandleLine(`{"jsonrpc":"2.0","id":1,"result":{}}`)
	runtime.HandleLine(`{"jsonrpc":"2.0","id":2,"result":{"thread":{"id":"thread-1"}}}`)

	lines := strings.Split(strings.TrimSpace(stdin.String()), "\n")
	var request struct {
		Params struct {
			Input []map[string]string `json:"input"`
		} `json:"params"`
	}
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &request); err != nil {
		t.Fatalf("decode the last request: %v", err)
	}
	want := []map[string]string{
		{"type": "text", "text": "$pdf make it smaller"},
		{"type": "skill", "name": "pdf", "path": "/h/skills/pdf/SKILL.md"},
	}
	if !reflect.DeepEqual(request.Params.Input, want) {
		t.Fatalf("input = %v, want %v", request.Params.Input, want)
	}
}

func TestCommandActivityShowsTheOutput(t *testing.T) {
	activity, ok := normalizeItem(item{
		ID: "c1", Type: "commandExecution", Status: "completed", Command: "echo reef-two", Cwd: "/tmp/chat",
		AggregatedOutput: "\x1b[32mreef-two\x1b[0m\n",
	}, true)
	if !ok {
		t.Fatal("normalizeItem() ok = false")
	}
	if activity.Detail != "reef-two" {
		t.Fatalf("detail = %q, want the output without colour codes, not the working folder", activity.Detail)
	}
	long := strings.Repeat("x", maxCommandOutputBytes) + "END"
	if got := commandOutput(long); !strings.HasSuffix(got, "END") || len(got) > maxCommandOutputBytes+len("…") {
		t.Fatalf("commandOutput(long) = %d bytes ending %q, want its last %d bytes", len(got), got[len(got)-3:], maxCommandOutputBytes)
	}
	running, _ := normalizeItem(item{ID: "c2", Type: "commandExecution", Command: "sleep 5", Cwd: "/tmp/chat"}, false)
	if running.Detail != "/tmp/chat" {
		t.Fatalf("running detail = %q, want none until the output arrives", running.Detail)
	}
}

func TestRunningCommandStreamsItsOutput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var activities []Activity
		runtime := New(&bytes.Buffer{}, Config{}, Callbacks{
			Activity: func(activity Activity) {
				mu.Lock()
				defer mu.Unlock()
				activities = append(activities, activity)
			},
		})
		delta := func(item, text string) {
			encoded, err := json.Marshal(text)
			if err != nil {
				t.Fatal(err)
			}
			runtime.HandleLine(`{"jsonrpc":"2.0","method":"item/commandExecution/outputDelta","params":{"threadId":"t1","turnId":"u1","itemId":"` + item + `","delta":` + string(encoded) + `}}`)
		}

		runtime.HandleLine(`{"jsonrpc":"2.0","method":"item/started","params":{"threadId":"t1","item":{"id":"c1","type":"commandExecution","status":"inProgress","command":"make test"}}}`)
		delta("c1", "ok  pkg/a\n")
		// Two more deltas within the interval go out together once it passes.
		delta("c1", "\x1b[31mFAIL\x1b[0m pkg/b\n")
		delta("c1", "ok  pkg/c\n")
		// An item that is not a running command gets no output.
		delta("other", "stray")
		time.Sleep(commandOutputInterval)
		synctest.Wait()
		// A delta that waits when the command ends is dropped: the end has the whole output.
		time.Sleep(commandOutputInterval / 2)
		delta("c1", "exit 1\n")
		delta("c1", "exit 1 again\n")
		runtime.HandleLine(`{"jsonrpc":"2.0","method":"item/completed","params":{"threadId":"t1","item":{"id":"c1","type":"commandExecution","status":"failed","command":"make test","aggregatedOutput":"ok  pkg/a\nFAIL pkg/b\nok  pkg/c\nexit 1\n"}}}`)
		delta("c1", "late")
		time.Sleep(2 * commandOutputInterval)
		synctest.Wait()

		type step struct{ status, label, detail string }
		mu.Lock()
		defer mu.Unlock()
		got := make([]step, 0, len(activities))
		for _, activity := range activities {
			got = append(got, step{activity.Status, activity.Label, activity.Detail})
		}
		want := []step{
			{"running", "make test", ""},
			{"running", "make test", "ok  pkg/a"},
			{"running", "make test", "ok  pkg/a\nFAIL pkg/b\nok  pkg/c"},
			{"failed", "make test", "ok  pkg/a\nFAIL pkg/b\nok  pkg/c\nexit 1"},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("activities = %+v, want %+v", got, want)
		}
	})
}

func TestRunningCommandKeepsTheEndOfALongOutput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var last Activity
		runtime := New(&bytes.Buffer{}, Config{}, Callbacks{Activity: func(activity Activity) {
			mu.Lock()
			defer mu.Unlock()
			last = activity
		}})
		runtime.HandleLine(`{"jsonrpc":"2.0","method":"item/started","params":{"threadId":"t1","item":{"id":"c1","type":"commandExecution","status":"inProgress","command":"yes"}}}`)

		line, err := json.Marshal(strings.Repeat("y", 100) + "\n")
		if err != nil {
			t.Fatal(err)
		}
		for range 200 {
			runtime.HandleLine(`{"jsonrpc":"2.0","method":"item/commandExecution/outputDelta","params":{"itemId":"c1","delta":` + string(line) + `}}`)
		}
		runtime.HandleLine(`{"jsonrpc":"2.0","method":"item/commandExecution/outputDelta","params":{"itemId":"c1","delta":"END"}}`)
		time.Sleep(commandOutputInterval)
		synctest.Wait()

		mu.Lock()
		defer mu.Unlock()
		if !strings.HasSuffix(last.Detail, "END") || len(last.Detail) > maxCommandOutputBytes+len("…") {
			t.Fatalf("detail = %d bytes, want the last %d bytes ending in END", len(last.Detail), maxCommandOutputBytes)
		}
		runtime.mu.Lock()
		defer runtime.mu.Unlock()
		if got := len(runtime.commandOutputs["c1"].text); got > maxRunningOutputBytes {
			t.Fatalf("kept output = %d bytes, want at most %d", got, maxRunningOutputBytes)
		}
	})
}

func TestTurnEndDropsAWaitingCommandOutput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var statuses []string
		runtime := New(&bytes.Buffer{}, Config{}, Callbacks{Activity: func(activity Activity) {
			mu.Lock()
			defer mu.Unlock()
			statuses = append(statuses, activity.Status+":"+activity.Detail)
		}})
		runtime.HandleLine(`{"jsonrpc":"2.0","method":"item/started","params":{"threadId":"t1","item":{"id":"c1","type":"commandExecution","status":"inProgress","command":"sleep 60"}}}`)
		runtime.HandleLine(`{"jsonrpc":"2.0","method":"item/commandExecution/outputDelta","params":{"itemId":"c1","delta":"one"}}`)
		runtime.HandleLine(`{"jsonrpc":"2.0","method":"item/commandExecution/outputDelta","params":{"itemId":"c1","delta":" two"}}`)
		runtime.complete("interrupted", nil)
		time.Sleep(2 * commandOutputInterval)
		synctest.Wait()

		mu.Lock()
		defer mu.Unlock()
		want := []string{"running:", "running:one", "stopped:one"}
		if !reflect.DeepEqual(statuses, want) {
			t.Fatalf("activities = %v, want %v", statuses, want)
		}
	})
}

func TestCommandItemKeepsItsExitCode(t *testing.T) {
	code := func(n int) *int { return &n }
	for _, tc := range []struct {
		name string
		raw  string
		want *int
	}{
		{"failed", `{"id":"c1","type":"commandExecution","status":"failed","command":"false","exitCode":2}`, code(2)},
		{"completed", `{"id":"c1","type":"commandExecution","status":"completed","command":"true","exitCode":0}`, code(0)},
		{"running", `{"id":"c1","type":"commandExecution","status":"inProgress","command":"sleep 5","exitCode":null}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var value item
			if err := json.Unmarshal([]byte(tc.raw), &value); err != nil {
				t.Fatal(err)
			}
			activity, ok := normalizeItem(value, tc.want != nil)
			if !ok {
				t.Fatal("item not normalized")
			}
			if !reflect.DeepEqual(activity.ExitCode, tc.want) {
				t.Fatalf("ExitCode = %v, want %v", activity.ExitCode, tc.want)
			}
		})
	}
}

func TestAnImageGenerationShowsTheFileCodexSaved(t *testing.T) {
	var value item
	if err := json.Unmarshal([]byte(`{"type":"imageGeneration","id":"ig_1","status":"completed",
		"result":"iVBORw0KGgo=","savedPath":"/Users/me/.codex/generated_images/t/ig_1.png","revisedPrompt":"A red circle"}`), &value); err != nil {
		t.Fatal(err)
	}
	event, ok := normalizeItem(value, true)
	if !ok {
		t.Fatal("the item is an activity")
	}
	if event.Kind != "image-generation" || event.Label != "/Users/me/.codex/generated_images/t/ig_1.png" || event.Detail != "A red circle" {
		t.Fatalf("activity = %+v, want the saved file and the prompt, not the base64", event)
	}
}

func TestOnlyARefusedResumeIsAnActiveWriterRefusal(t *testing.T) {
	for _, tc := range []struct {
		name         string
		conversation string
		line         string
	}{
		{
			name:         "thread/start error is not classified as busy",
			conversation: "",
			line:         `{"jsonrpc":"2.0","id":2,"error":{"code":-32600,"message":"thread already has an active writer"}}`,
		},
		{
			name:         "turn/start error is not classified as busy",
			conversation: "thread-1",
			line:         `{"jsonrpc":"2.0","id":3,"error":{"code":-32600,"message":"thread thread-1 already has an active writer"}}`,
		},
		{
			name:         "late turn/completed failure with same phrase is not classified as busy",
			conversation: "thread-1",
			line:         `{"jsonrpc":"2.0","method":"turn/completed","params":{"threadId":"thread-1","turn":{"id":"turn-1","status":"failed","error":{"message":"thread thread-1 already has an active writer"}}}}`,
		},
		{
			name:         "error notification with same phrase is not classified as busy",
			conversation: "thread-1",
			line:         `{"jsonrpc":"2.0","method":"error","params":{"willRetry":false,"error":{"message":"thread thread-1 already has an active writer"}}}`,
		},
		{
			name:         "unrelated thread/resume error is not classified as busy",
			conversation: "thread-1",
			line:         `{"jsonrpc":"2.0","id":2,"error":{"code":-32600,"message":"no rollout found for thread id thread-1"}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotErr error
			runtime := New(&bytes.Buffer{}, Config{Conversation: tc.conversation}, Callbacks{
				Error: func(err error) { gotErr = err },
				Complete: func(completion Completion) {
					if completion.Err != nil {
						gotErr = completion.Err
					}
				},
			})
			runtime.HandleLine(tc.line)
			if gotErr == nil {
				t.Fatal("expected an error, got nil")
			}
			if errors.Is(gotErr, providers.ErrSessionBusy) {
				t.Fatalf("errors.Is(%v, ErrSessionBusy) = true, want false", gotErr)
			}
		})
	}
}

func TestStrayStdoutLinesAreSkippedUntilThreshold(t *testing.T) {
	t.Run("stray lines do not fail the turn and routable messages reset the counter", func(t *testing.T) {
		var stdin bytes.Buffer
		var gotErr error
		var captured string
		runtime := New(&stdin, Config{}, Callbacks{
			Conversation: func(id string) error {
				captured = id
				return nil
			},
			Error: func(err error) { gotErr = err },
		})
		if err := runtime.Start(); err != nil {
			t.Fatalf("Start() error = %v", err)
		}
		for range maxConsecutiveStrayLines {
			runtime.HandleLine("warning: codex shim update available")
		}
		runtime.HandleLine(`{"jsonrpc":"2.0","id":1,"result":{}}`)
		for range maxConsecutiveStrayLines {
			runtime.HandleLine(`{"notice":"not json-rpc"}`)
		}
		runtime.HandleLine(`{"jsonrpc":"2.0","id":2,"result":{"thread":{"id":"thread-stray"}}}`)
		runtime.HandleLine(`{"error":{"message":"unrelated structured diagnostic"}}`)
		if gotErr != nil {
			t.Fatalf("unexpected error = %v", gotErr)
		}
		if runtime.Completed() {
			t.Fatal("runtime settled unexpectedly")
		}
		if captured != "thread-stray" {
			t.Fatalf("captured conversation = %q, want thread-stray", captured)
		}
	})

	t.Run("pure noise fails after exceeding consecutive stray line limit", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			line string
		}{
			{name: "non-JSON", line: "warning: noisy output"},
			{name: "unroutable JSON", line: `{"foo":"bar"}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var gotErr error
				runtime := New(&bytes.Buffer{}, Config{}, Callbacks{
					Error: func(err error) { gotErr = err },
				})
				for range maxConsecutiveStrayLines {
					runtime.HandleLine(tc.line)
				}
				if gotErr != nil || runtime.Completed() {
					t.Fatalf("failed at threshold: err=%v completed=%v", gotErr, runtime.Completed())
				}
				runtime.HandleLine(tc.line)
				if gotErr == nil || !runtime.Completed() {
					t.Fatalf("expected failure past threshold: err=%v completed=%v", gotErr, runtime.Completed())
				}
			})
		}
	})
}
