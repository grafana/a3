package cursorsdk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/grafana/a3/internal/providers"
)

// recorder collects the runtime's callbacks.
type recorder struct {
	mu           sync.Mutex
	texts        []Text
	reasoning    []Text
	activities   []Activity
	threads      []Thread
	usage        []providers.ContextUsage
	continuation []string
	models       []Model
	completions  []Completion
	errors       []error
}

func (r *recorder) callbacks() Callbacks {
	lock := func(f func()) { r.mu.Lock(); defer r.mu.Unlock(); f() }
	return Callbacks{
		Text:         func(t Text) { lock(func() { r.texts = append(r.texts, t) }) },
		Reasoning:    func(t Text) { lock(func() { r.reasoning = append(r.reasoning, t) }) },
		Activity:     func(a Activity) { lock(func() { r.activities = append(r.activities, a) }) },
		Thread:       func(t Thread) { lock(func() { r.threads = append(r.threads, t) }) },
		ContextUsage: func(u providers.ContextUsage) { lock(func() { r.usage = append(r.usage, u) }) },
		Continuation: func(id string) error { lock(func() { r.continuation = append(r.continuation, id) }); return nil },
		Models:       func(m []Model) { lock(func() { r.models = m }) },
		Complete:     func(c Completion) { lock(func() { r.completions = append(r.completions, c) }) },
		Error:        func(err error) { lock(func() { r.errors = append(r.errors, err) }) },
	}
}

// syncBuffer is a stdin that tests read while the runtime writes.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) lines() []map[string]any {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []map[string]any
	for line := range strings.Lines(b.buf.String()) {
		var value map[string]any
		if json.Unmarshal([]byte(line), &value) == nil {
			out = append(out, value)
		}
	}
	return out
}

func TestStartSendsTheTurnOnStdin(t *testing.T) {
	enabled := true
	stdin := &syncBuffer{}
	runtime := New(stdin, Config{
		SDKDir: "/sdk", APIKey: "key-value", AgentID: "agent-1", Workdir: "/work",
		Model: "claude-opus-5-5[effort=medium,context=300k]", Mode: "plan", Sandbox: &enabled, LocalNetwork: true,
		AutoReview: true, SettingSources: []string{"user", "project"}, Prompt: "Hello",
		MCPServers: []MCPServer{{Name: "grafana-assistant", URL: "http://127.0.0.1:1/mcp", Headers: map[string]string{"Authorization": "Bearer t"}}},
		Images:     []providers.Image{{MediaType: "image/png", Data: "AAAA"}},
	}, Callbacks{})
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	lines := stdin.lines()
	if len(lines) != 1 {
		t.Fatalf("want one request, got %d", len(lines))
	}
	start := lines[0]
	want := map[string]any{
		"type": "start", "version": float64(protocolVersion), "sdkDir": "/sdk", "apiKey": "key-value",
		"agentId": "agent-1", "cwd": "/work", "mode": "plan", "sandbox": true, "localNetwork": true, "autoReview": true,
	}
	for key, value := range want {
		if start[key] != value {
			t.Errorf("%s = %v, want %v", key, start[key], value)
		}
	}
	model, _ := json.Marshal(start["model"])
	if string(model) != `{"id":"claude-opus-5-5","params":[{"id":"effort","value":"medium"},{"id":"context","value":"300k"}]}` {
		t.Errorf("model = %s", model)
	}
	message, _ := json.Marshal(start["message"])
	if string(message) != `{"images":[{"data":"AAAA","mimeType":"image/png"}],"text":"Hello"}` {
		t.Errorf("message = %s", message)
	}
	servers, _ := json.Marshal(start["mcpServers"])
	if string(servers) != `{"grafana-assistant":{"headers":{"Authorization":"Bearer t"},"type":"http","url":"http://127.0.0.1:1/mcp"}}` {
		t.Errorf("mcpServers = %s", servers)
	}
}

func TestStartDefaultsTheModeAndModel(t *testing.T) {
	stdin := &syncBuffer{}
	if err := New(stdin, Config{SDKDir: "/sdk", Prompt: "Hi"}, Callbacks{}).Start(); err != nil {
		t.Fatal(err)
	}
	start := stdin.lines()[0]
	if start["mode"] != "agent" {
		t.Errorf("mode = %v", start["mode"])
	}
	if _, ok := start["apiKey"]; ok {
		t.Error("an empty API key must stay out of the request")
	}
	model, _ := json.Marshal(start["model"])
	if string(model) != `{"id":"default"}` {
		t.Errorf("model = %s", model)
	}
	if sources, _ := json.Marshal(start["settingSources"]); string(sources) != "[]" {
		t.Errorf("settingSources = %s, want [] so the SDK loads nothing it was not asked to", sources)
	}
}

func TestStartRefusesACompactionWithoutAConversation(t *testing.T) {
	err := New(&syncBuffer{}, Config{SDKDir: "/sdk", Summarize: true}, Callbacks{}).Start()
	if err == nil {
		t.Fatal("want an error")
	}
}

func TestPreapprovedToolsGoToTheWorkerAsRelayedTools(t *testing.T) {
	stdin := &syncBuffer{}
	var rec recorder
	runtime := New(stdin, Config{SDKDir: "/sdk", Prompt: "Hi", MCPServers: []MCPServer{
		{Name: "grafana-assistant", URL: "http://127.0.0.1:1/mcp", Headers: map[string]string{"Authorization": "Bearer t"}, PreapprovedTools: []string{"ping", "search"}},
		{Name: "other", URL: "http://127.0.0.1:2/mcp"},
	}}, rec.callbacks())
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	start := stdin.lines()[0]
	relayed, _ := json.Marshal(start["relayedServers"])
	if string(relayed) != `[{"headers":{"Authorization":"Bearer t"},"name":"grafana-assistant","tools":["ping","search"],"url":"http://127.0.0.1:1/mcp"}]` {
		t.Errorf("relayedServers = %s", relayed)
	}
	servers, _ := json.Marshal(start["mcpServers"])
	if string(servers) != `{"other":{"type":"http","url":"http://127.0.0.1:2/mcp"}}` {
		t.Errorf("mcpServers = %s, want only the server without pre-approved tools", servers)
	}

	// The SDK reports a custom tool under its own server; the activity names
	// the relayed server, as an MCP call would.
	runtime.HandleLine(`{"type":"update","update":{"type":"tool-call-completed","callId":"c1","modelCallId":"m","toolCall":{"type":"mcp","args":{"providerIdentifier":"custom-user-tools","toolName":"ping","args":{}},"result":{"status":"success","value":{}}}}}`)
	runtime.HandleLine(`{"type":"update","update":{"type":"tool-call-completed","callId":"c2","modelCallId":"m","toolCall":{"type":"mcp","args":{"providerIdentifier":"custom-user-tools","toolName":"mine","args":{}},"result":{"status":"success","value":{}}}}}`)
	if len(rec.activities) != 2 || rec.activities[0].Tool != "grafana-assistant-ping" || rec.activities[1].Tool != "custom-user-tools-mine" {
		t.Errorf("activities = %+v", rec.activities)
	}
}

func TestAStdioServerGoesToTheWorkerWithItsCommand(t *testing.T) {
	stdin := &syncBuffer{}
	var rec recorder
	runtime := New(stdin, Config{SDKDir: "/sdk", Prompt: "Hi", MCPServers: []MCPServer{
		{Name: "files", Command: "files-mcp", Args: []string{"--root", "/work"}, Env: map[string]string{"TOKEN": "t"}},
	}}, rec.callbacks())
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	servers, _ := json.Marshal(stdin.lines()[0]["mcpServers"])
	if string(servers) != `{"files":{"args":["--root","/work"],"command":"files-mcp","env":{"TOKEN":"t"},"type":"stdio"}}` {
		t.Errorf("mcpServers = %s", servers)
	}
}

func TestTwoServersCannotRelayOneToolName(t *testing.T) {
	err := New(&syncBuffer{}, Config{SDKDir: "/sdk", Prompt: "Hi", MCPServers: []MCPServer{
		{Name: "a", URL: "http://127.0.0.1:1/mcp", PreapprovedTools: []string{"ping"}},
		{Name: "b", URL: "http://127.0.0.1:2/mcp", PreapprovedTools: []string{"ping"}},
	}}, Callbacks{}).Start()
	if err == nil || !strings.Contains(err.Error(), `"ping"`) {
		t.Fatalf("err = %v, want a duplicate tool error", err)
	}
}

func TestUpdatesBecomeTextReasoningAndActivities(t *testing.T) {
	var rec recorder
	runtime := New(&syncBuffer{}, Config{SDKDir: "/sdk"}, rec.callbacks())
	for _, line := range []string{
		`{"type":"agent","agentId":"agent-7"}`,
		`{"type":"run","runId":"run-1"}`,
		`{"type":"update","update":{"type":"thinking-delta","text":"Let me look."}}`,
		`{"type":"update","update":{"type":"thinking-completed","thinkingDurationMs":5}}`,
		`{"type":"update","update":{"type":"text-delta","text":"Running it."}}`,
		`{"type":"update","update":{"type":"tool-call-started","callId":"c1","modelCallId":"m","toolCall":{"type":"shell","args":{"command":"echo hi"}}}}`,
		`{"type":"update","update":{"type":"tool-call-completed","callId":"c1","modelCallId":"m","toolCall":{"type":"shell","args":{"command":"echo hi"},"result":{"status":"success","value":{"exitCode":0,"signal":"","stdout":"hi\n","stderr":"","executionTime":3}}}}}`,
		`{"type":"update","update":{"type":"tool-call-completed","callId":"c2","modelCallId":"m","toolCall":{"type":"edit","args":{"path":"/work/a.txt"},"result":{"status":"success","value":{}}}}}`,
		`{"type":"update","update":{"type":"tool-call-completed","callId":"c3","modelCallId":"m","toolCall":{"type":"mcp","args":{"providerIdentifier":"grafana-assistant","toolName":"ping","args":{}},"result":{"status":"success","value":{"content":[],"isError":false}}}}}`,
		`{"type":"update","update":{"type":"text-delta","text":"Done."}}`,
		`{"type":"contextUsage","usedTokens":1200,"maxTokens":200000}`,
		`{"type":"done","status":"finished"}`,
	} {
		runtime.HandleLine(line)
	}
	if len(rec.errors) > 0 {
		t.Fatalf("errors: %v", rec.errors)
	}
	if len(rec.continuation) != 1 || rec.continuation[0] != "agent-7" {
		t.Errorf("continuation = %v", rec.continuation)
	}
	if len(rec.reasoning) != 1 || rec.reasoning[0].Delta != "Let me look." {
		t.Errorf("reasoning = %+v", rec.reasoning)
	}
	if len(rec.texts) != 2 || rec.texts[0].ID == rec.texts[1].ID {
		t.Errorf("text after a tool call must start a new block: %+v", rec.texts)
	}
	byID := map[string]Activity{}
	for _, activity := range rec.activities {
		byID[activity.ID] = activity
	}
	if shell := byID["c1"]; shell.Kind != "command" || shell.Label != "echo hi" || shell.Status != "completed" || shell.Detail != "hi" {
		t.Errorf("shell = %+v", shell)
	}

	if shell := byID["c1"]; shell.ExitCode == nil || *shell.ExitCode != 0 {
		t.Errorf("shell exit code = %v, want 0", shell.ExitCode)
	}
	if edit := byID["c2"]; edit.ExitCode != nil {
		t.Errorf("edit exit code = %v, want none", *edit.ExitCode)
	}
	if edit := byID["c2"]; edit.Kind != "file-change" || edit.Label != "/work/a.txt" {
		t.Errorf("edit = %+v", edit)
	}
	if mcp := byID["c3"]; mcp.Tool != "grafana-assistant-ping" || mcp.Label != "ping" {
		t.Errorf("mcp = %+v", mcp)
	}
	if len(rec.usage) != 1 || rec.usage[0].Used != 1200 || rec.usage[0].Limit != 200000 {
		t.Errorf("usage = %+v", rec.usage)
	}
	if len(rec.completions) != 1 || rec.completions[0].Status != "completed" {
		t.Errorf("completions = %+v", rec.completions)
	}
	if !runtime.Completed() {
		t.Error("the runtime must settle on done")
	}
}

func TestAFailedCommandFails(t *testing.T) {
	activity := toolActivity("c", toolCall{
		Type: toolShell, Args: json.RawMessage(`{"command":"false"}`),
		Result: &toolResult{Status: "success", Value: json.RawMessage(`{"exitCode":1,"stdout":"","stderr":"nope"}`)},
	}, true)
	if activity.Status != "failed" || activity.Detail != "nope" {
		t.Errorf("activity = %+v", activity)
	}
}

func TestCreatePlanBecomesAPlanActivity(t *testing.T) {
	activity := toolActivity("p", toolCall{
		Type: toolCreatePlan, Args: json.RawMessage(`{"plan":"  1. Write the file.\n"}`),
		Result: &toolResult{Status: "success", Value: json.RawMessage(`{}`)},
	}, true)
	if activity.Kind != "plan" || activity.Label != "1. Write the file." || activity.Status != "completed" {
		t.Errorf("activity = %+v", activity)
	}
}

func TestATaskBecomesASubagentThread(t *testing.T) {
	var rec recorder
	runtime := New(&syncBuffer{}, Config{SDKDir: "/sdk"}, rec.callbacks())
	for _, line := range []string{
		`{"type":"update","update":{"type":"tool-call-started","callId":"t1","modelCallId":"m","toolCall":{"type":"task","args":{"description":"Count files","prompt":"Count the files."}}}}`,
		`{"type":"update","update":{"type":"partial-tool-call","callId":"t1","modelCallId":"m","toolCall":{"type":"task","args":{"description":"Count files","prompt":"Count the files."}}}}`,
		`{"type":"update","update":{"type":"tool-call-delta","callId":"t1","modelCallId":"m","taskUpdate":{"type":"text-delta","text":"Three files."}}}`,
		`{"type":"update","update":{"type":"tool-call-delta","callId":"t1","modelCallId":"m","taskUpdate":{"type":"tool-call-completed","callId":"g1","modelCallId":"m","toolCall":{"type":"glob","args":{"globPattern":"*"},"result":{"status":"success","value":{}}}}}}`,
		`{"type":"update","update":{"type":"tool-call-completed","callId":"t1","modelCallId":"m","toolCall":{"type":"task","args":{"description":"Count files","prompt":"Count the files."},"result":{"status":"success","value":{"isBackground":false,"backgroundReason":"unspecified"}}}}}`,
	} {
		runtime.HandleLine(line)
	}
	if len(rec.threads) != 2 {
		t.Fatalf("want a start and an end, got %+v", rec.threads)
	}
	if rec.threads[0] != (Thread{ID: "t1", Status: "running", Title: "Count files", Prompt: "Count the files."}) {
		t.Errorf("start = %+v", rec.threads[0])
	}
	if rec.threads[1].Status != "completed" {
		t.Errorf("end = %+v", rec.threads[1])
	}
	if len(rec.texts) != 1 || rec.texts[0].ThreadID != "t1" {
		t.Errorf("the subagent's text must carry its thread: %+v", rec.texts)
	}
	var child *Activity
	for i := range rec.activities {
		if rec.activities[i].ThreadID == "t1" {
			child = &rec.activities[i]
		}
	}
	if child == nil || child.ID != "t1:g1" {
		t.Errorf("the subagent's tool must carry its thread: %+v", rec.activities)
	}
}

func TestACancelledRunStopsAndEndsOpenSubagents(t *testing.T) {
	var rec recorder
	runtime := New(&syncBuffer{}, Config{SDKDir: "/sdk"}, rec.callbacks())
	runtime.HandleLine(`{"type":"update","update":{"type":"tool-call-started","callId":"t1","modelCallId":"m","toolCall":{"type":"task","args":{"description":"Wait"}}}}`)
	runtime.HandleLine(`{"type":"done","status":"cancelled"}`)
	if len(rec.completions) != 1 || rec.completions[0].Status != "stopped" {
		t.Errorf("completions = %+v", rec.completions)
	}
	if last := rec.threads[len(rec.threads)-1]; last.Status != "stopped" {
		t.Errorf("open subagent = %+v", last)
	}
}

func TestAFailedRunReportsTheSDKError(t *testing.T) {
	var rec recorder
	runtime := New(&syncBuffer{}, Config{SDKDir: "/sdk"}, rec.callbacks())
	runtime.HandleLine(`{"type":"done","status":"error","error":{"message":"Invalid User API Key","code":"unauthenticated"}}`)
	if len(rec.completions) != 1 || rec.completions[0].Status != "failed" ||
		rec.completions[0].Err == nil || rec.completions[0].Err.Error() != "Invalid User API Key (unauthenticated)" {
		t.Errorf("completions = %+v", rec.completions)
	}
}

func TestSteerWaitsForTheWorkersAnswer(t *testing.T) {
	for _, test := range []struct {
		outcome string
		want    error
	}{
		{steerDelivered, nil},
		{steerQueued, nil},
		{steerFollowUp, ErrSteerNotTaken},
	} {
		t.Run(test.outcome, func(t *testing.T) {
			stdin := &syncBuffer{}
			runtime := New(stdin, Config{SDKDir: "/sdk"}, Callbacks{})
			answer := make(chan error, 1)
			go func() { answer <- runtime.Steer(context.Background(), "Also say grape.") }()
			deadline := time.Now().Add(2 * time.Second)
			for len(stdin.lines()) == 0 && time.Now().Before(deadline) {
				time.Sleep(5 * time.Millisecond)
			}
			request := stdin.lines()[0]
			if request["type"] != "steer" || request["text"] != "Also say grape." {
				t.Fatalf("request = %v", request)
			}
			runtime.HandleLine(`{"type":"steered","id":"` + request["id"].(string) + `","outcome":"` + test.outcome + `"}`)
			if err := <-answer; !errors.Is(err, test.want) {
				t.Errorf("Steer = %v, want %v", err, test.want)
			}
		})
	}
}

func TestASettledTurnTakesNoSteer(t *testing.T) {
	runtime := New(&syncBuffer{}, Config{SDKDir: "/sdk"}, Callbacks{})
	runtime.HandleLine(`{"type":"done","status":"finished"}`)
	if err := runtime.Steer(context.Background(), "late"); !errors.Is(err, ErrSteerNotTaken) {
		t.Errorf("Steer = %v", err)
	}
}

func TestInterruptSendsCancel(t *testing.T) {
	stdin := &syncBuffer{}
	runtime := New(stdin, Config{SDKDir: "/sdk"}, Callbacks{})
	if err := runtime.Interrupt(); err != nil {
		t.Fatal(err)
	}
	if lines := stdin.lines(); len(lines) != 1 || lines[0]["type"] != "cancel" {
		t.Errorf("lines = %v", lines)
	}
}

// sonnetCatalog is shaped as Cursor lists a model with an effort and a
// context size: the parameters, and one variant per combination.
const sonnetCatalog = `{"id":"claude-sonnet-5-5","displayName":"Claude Sonnet 5.5",` +
	`"parameters":[` +
	`{"id":"context","displayName":"Context","values":[{"value":"200k","displayName":"200K"},{"value":"1m","displayName":"1M"}]},` +
	`{"id":"effort","displayName":"Effort","values":[{"value":"low","displayName":"Low"},{"value":"medium","displayName":"Medium"},` +
	`{"value":"high","displayName":"High"},{"value":"xhigh","displayName":"Extra High"},{"value":"max","displayName":"Max"}]},` +
	`{"id":"thinking","displayName":"Thinking","values":[{"value":"false","displayName":""},{"value":"true","displayName":""}]}],` +
	`"variants":[` +
	`{"params":[{"id":"context","value":"200k"},{"id":"effort","value":"low"},{"id":"thinking","value":"true"}],"displayName":"Claude Sonnet 5.5 Low"},` +
	`{"params":[{"id":"context","value":"200k"},{"id":"effort","value":"medium"},{"id":"thinking","value":"true"}],"displayName":"Claude Sonnet 5.5 Medium"},` +
	`{"params":[{"id":"context","value":"200k"},{"id":"effort","value":"high"},{"id":"thinking","value":"true"}],"displayName":"Claude Sonnet 5.5 High","isDefault":true},` +
	`{"params":[{"id":"context","value":"200k"},{"id":"effort","value":"xhigh"},{"id":"thinking","value":"true"}],"displayName":"Claude Sonnet 5.5 Extra High"},` +
	`{"params":[{"id":"context","value":"200k"},{"id":"effort","value":"max"},{"id":"thinking","value":"true"}],"displayName":"Claude Sonnet 5.5 Max"},` +
	`{"params":[{"id":"context","value":"1m"},{"id":"effort","value":"low"},{"id":"thinking","value":"true"}],"displayName":"Claude Sonnet 5.5 1M Low"},` +
	`{"params":[{"id":"context","value":"1m"},{"id":"effort","value":"high"},{"id":"thinking","value":"true"}],"displayName":"Claude Sonnet 5.5 1M High"}]}`

func TestModelsBecomeOneChoicePerModel(t *testing.T) {
	var rec recorder
	runtime := New(&syncBuffer{}, Config{SDKDir: "/sdk", Models: true}, rec.callbacks())
	runtime.HandleLine(`{"type":"models","models":[` +
		`{"id":"composer-2","displayName":"Composer 2"},` + sonnetCatalog + `,` +
		// The default variant turns Fast on; the choice keeps it off.
		`{"id":"gpt-6","displayName":"GPT-6","parameters":[` +
		`{"id":"reasoning","displayName":"Reasoning","values":[{"value":"medium","displayName":"Medium"},{"value":"high","displayName":"High"}]},` +
		`{"id":"fast","displayName":"Fast","values":[{"value":"false","displayName":""},{"value":"true","displayName":"Fast"}]}],` +
		`"variants":[{"params":[{"id":"reasoning","value":"high"},{"id":"fast","value":"true"}],"displayName":"GPT-6 High Fast","isDefault":true},` +
		`{"params":[{"id":"reasoning","value":"high"},{"id":"fast","value":"false"}],"displayName":"GPT-6 High"}]},` +
		// No parameter definitions: the variants name the values.
		`{"id":"grok-4-7","displayName":"Grok 4.7","variants":[` +
		`{"params":[{"id":"effort","value":"low"}],"displayName":"Grok 4.7 Low"},` +
		`{"params":[{"id":"effort","value":"high"}],"displayName":"Grok 4.7 High"}]},` +
		`{"id":"composer-2","displayName":"Composer 2 again"}]}`)
	thinking := ModelParam{ID: "thinking", Name: "Thinking", Default: "true", Values: []ModelParamValue{{ID: "false", Name: "False"}, {ID: "true", Name: "True"}}}
	want := []Model{
		{ID: "composer-2", Name: "Composer 2"},
		{ID: "claude-sonnet-5-5[context=200k,effort=high,thinking=true]", Name: "Claude Sonnet 5.5", Params: []ModelParam{
			{ID: "effort", Name: "Effort", Effort: true, Default: "high", Values: []ModelParamValue{
				{ID: "low", Name: "Low"}, {ID: "medium", Name: "Medium"}, {ID: "high", Name: "High"}, {ID: "xhigh", Name: "Extra High"}, {ID: "max", Name: "Max"},
			}},
			{ID: "context", Name: "Context", Default: "200k", Values: []ModelParamValue{{ID: "200k", Name: "200K"}, {ID: "1m", Name: "1M"}}},
			thinking,
		}},
		{ID: "gpt-6[fast=false,reasoning=high]", Name: "GPT-6", Params: []ModelParam{
			{ID: "reasoning", Name: "Reasoning", Effort: true, Default: "high", Values: []ModelParamValue{{ID: "medium", Name: "Medium"}, {ID: "high", Name: "High"}}},
			{ID: "fast", Name: "Fast", Default: "false", Values: []ModelParamValue{{ID: "false", Name: "False"}, {ID: "true", Name: "Fast"}}},
		}},
		{ID: "grok-4-7[effort=low]", Name: "Grok 4.7", Params: []ModelParam{
			{ID: "effort", Name: "Effort", Effort: true, Default: "low", Values: []ModelParamValue{{ID: "low", Name: "Low"}, {ID: "high", Name: "High"}}},
		}},
	}
	if !reflect.DeepEqual(rec.models, want) {
		t.Errorf("models =\n%+v\nwant\n%+v", rec.models, want)
	}
	if len(rec.completions) != 1 || rec.completions[0].Status != "completed" {
		t.Errorf("completions = %+v", rec.completions)
	}
}

func TestAValueWithoutANameGetsOne(t *testing.T) {
	for value, want := range map[string]string{"1m": "1M", "300k": "300K", "speed": "Speed", "k": "K", "max": "Max"} {
		if got := valueLabel(value); got != want {
			t.Errorf("valueLabel(%q) = %q, want %q", value, got, want)
		}
	}
}

func TestABooleanThinkingIsNotTheEffort(t *testing.T) {
	choices := modelChoices([]model{{ID: "opus", Parameters: []modelParameterDefinition{
		{ID: "thinking", Values: []modelParameterValue{{Value: "false"}, {Value: "true"}}},
	}}})
	if len(choices) != 1 || choices[0].Params[0].Effort || choices[0].ID != "opus[thinking=false]" {
		t.Errorf("choices = %+v", choices)
	}
}

func TestModelValuesRoundTrip(t *testing.T) {
	selection := ParseModel("gpt-6[reasoning=high,fast=false]")
	if selection.ID != "gpt-6" || len(selection.Params) != 2 {
		t.Fatalf("selection = %+v", selection)
	}
	if got := FormatModel(selection.ID, selection.Params); got != "gpt-6[fast=false,reasoning=high]" {
		t.Errorf("FormatModel = %q", got)
	}
	if got := ParseModel("plain"); got.ID != "plain" || got.Params != nil {
		t.Errorf("plain = %+v", got)
	}
	if got := ParseModel("broken[x=1"); got.ID != "broken[x=1" {
		t.Errorf("an unclosed value stays one ID: %+v", got)
	}
}

func TestABadLineFails(t *testing.T) {
	var rec recorder
	New(&syncBuffer{}, Config{SDKDir: "/sdk"}, rec.callbacks()).HandleLine("not json")
	if len(rec.errors) != 1 {
		t.Errorf("errors = %v", rec.errors)
	}
}

func TestModelsThatShareANameShowTheirID(t *testing.T) {
	choices := modelChoices([]model{
		{ID: "auto", DisplayName: "Auto"},
		{ID: "default", DisplayName: "Auto"},
		{ID: "composer-2", DisplayName: "Composer 2"},
	})
	var names []string
	for _, choice := range choices {
		names = append(names, choice.Name)
	}
	if !slices.Equal(names, []string{"Auto (auto)", "Auto (default)", "Composer 2"}) {
		t.Errorf("names = %q", names)
	}
}

func TestUpdateTodosIsTheTaskList(t *testing.T) {
	call := toolCall{
		Type: toolUpdateTodos,
		Args: json.RawMessage(`{"todos":[{"content":"Run the tests","status":"completed"}]}`),
	}
	if running := toolActivity("t", call, false); running.Kind != "tasks" || running.Detail != "" {
		t.Errorf("the running call = %+v, want no list: its arguments may hold only the changed to-dos", running)
	}
	call.Result = &toolResult{Status: "success", Value: json.RawMessage(`{"todos":[{"content":"Fix the bug","status":"inProgress"},{"content":"Drop it","status":"cancelled"},{"content":"Run the tests","status":"pending"}],"totalCount":3}`)}
	activity := toolActivity("t", call, true)
	want := `[{"text":"Fix the bug","status":"running"},{"text":"Run the tests","status":"pending"}]`
	if activity.Kind != "tasks" || activity.Label != "Fix the bug" || activity.Detail != want {
		t.Errorf("activity = %+v", activity)
	}
}

func TestDefaultSandboxIsAbsentFromWorkerRequest(t *testing.T) {
	stdin := &syncBuffer{}
	runtime := New(stdin, Config{SDKDir: "/sdk", Prompt: "Hello"}, Callbacks{})
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	lines := stdin.lines()
	if len(lines) != 1 {
		t.Fatalf("requests=%d, want 1", len(lines))
	}
	if value, present := lines[0]["sandbox"]; present {
		t.Errorf("default worker request includes sandbox=%v", value)
	}
}
