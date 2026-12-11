package a3

import (
	"testing"
	"time"

	provideracp "github.com/grafana/a3/internal/providers/acp"
	providerclaude "github.com/grafana/a3/internal/providers/claude"
)

func TestSupportedValueCapabilitiesAcrossLifecycle(t *testing.T) {
	for _, test := range []struct {
		provider           Provider
		prompt, background bool
	}{
		{Claude, false, true}, {Codex, false, false},
		{Gemini, true, false}, {Cursor, true, false}, {Qwen, true, false},
		{Opencode, true, false}, {Antigravity, true, false},
		{Pi, false, false}, {CursorSDK, false, false}, {TestEcho, false, false},
		{GrafanaAssistant, false, false}, {"", false, false}, {"unknown", false, false},
	} {
		provider := test.provider
		for _, native := range []bool{false, true} {
			t.Run(string(provider)+"/native="+map[bool]string{false: "false", true: "true"}[native], func(t *testing.T) {
				r := &Conversation{req: Request{Provider: provider}, native: native, ready: make(chan struct{}), done: make(chan struct{})}
				prompt := SupportedValue{Supported: native && test.prompt}
				background := SupportedValue{Supported: native && test.background}
				check := func(stage string) {
					t.Helper()
					if got := r.PromptRunning(); got != prompt {
						t.Errorf("%s PromptRunning() = %+v, want %+v", stage, got, prompt)
					}
					if got := r.BackgroundOnly(); got != background {
						t.Errorf("%s BackgroundOnly() = %+v, want %+v", stage, got, background)
					}
				}
				check("before ready: no observation")
				r.markReady()
				check("ready without runtime: no observation")
				close(r.done)
				check("finished: capability retained")
			})
		}
	}
	// A zero conversation has no selected transport or observation.
	var zero Conversation
	if got := zero.PromptRunning(); got != (SupportedValue{}) {
		t.Fatalf("zero PromptRunning = %+v", got)
	}
	if got := zero.BackgroundOnly(); got != (SupportedValue{}) {
		t.Fatalf("zero BackgroundOnly = %+v", got)
	}
}

func TestSupportedValuePromptRunningObservedLifecycle(t *testing.T) {
	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	r, err := client.Start(t.Context(), Request{Provider: Gemini, Prompt: "hello", Workdir: "/workspace"})
	if err != nil {
		t.Fatal(err)
	}
	p := fake.waitForProcess(t)
	defer p.finish(nil)
	waitSupportedValue(t, r.PromptRunning, SupportedValue{Supported: true})
	startACPSession(t, p)
	waitSupportedValue(t, r.PromptRunning, SupportedValue{Value: true, Supported: true})
	if got := r.BackgroundOnly(); got != (SupportedValue{}) {
		t.Fatalf("ACP BackgroundOnly = %+v", got)
	}
	p.stdout.WriteString(`{"jsonrpc":"2.0","id":3,"result":{"stopReason":"end_turn"}}` + "\n")
	waitSupportedValue(t, r.PromptRunning, SupportedValue{Supported: true})
	if _, err := waitForACPExit(t, p, r); err != nil {
		t.Fatal(err)
	}
	if got := r.PromptRunning(); got != (SupportedValue{Supported: true}) {
		t.Fatalf("finished PromptRunning = %+v", got)
	}
}

func TestSupportedValuePromptRunningCompletionOverridesObservation(t *testing.T) {
	stdin := &recordingWriteCloser{}
	runtime := provideracp.NewRuntime(stdin, provideracp.Config{Agent: "gemini", Prompt: "hello", Workdir: "/workspace"}, provideracp.Callbacks{})
	t.Cleanup(func() {
		if err := runtime.Stop(); err != nil {
			t.Error(err)
		}
	})
	r := &Conversation{req: Request{Provider: Gemini}, native: true, ready: make(chan struct{}), done: make(chan struct{}), acpRPC: runtime}
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	runtime.HandleLine(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}`)
	waitForRPCCommands(t, stdin, 2)
	runtime.HandleLine(`{"jsonrpc":"2.0","id":2,"result":{"sessionId":"ses_1"}}`)
	waitForRPCCommands(t, stdin, 3)
	// The runtime can observe a prompt before startup publishes readiness.
	if got := r.PromptRunning(); got != (SupportedValue{Supported: true}) {
		t.Fatalf("before ready PromptRunning = %+v", got)
	}
	r.markReady()
	waitSupportedValue(t, r.PromptRunning, SupportedValue{Value: true, Supported: true})
	close(r.done)
	if got := r.PromptRunning(); got != (SupportedValue{Supported: true}) {
		t.Fatalf("finished PromptRunning = %+v", got)
	}
}

func TestSupportedValueBackgroundOnlyObservedLifecycle(t *testing.T) {
	stdin := &recordingWriteCloser{}
	runtime := providerclaude.NewRuntime(stdin, providerclaude.RuntimeConfig{Prompt: "hello"}, providerclaude.RuntimeCallbacks{})
	r := &Conversation{req: Request{Provider: Claude}, native: true, ready: make(chan struct{}), done: make(chan struct{}), claudeRPC: runtime}
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	r.markReady()
	if got := r.BackgroundOnly(); got != (SupportedValue{Supported: true}) {
		t.Fatalf("startup BackgroundOnly = %+v", got)
	}
	runtime.HandleLine(`{"type":"control_response","response":{"subtype":"success","request_id":"a3-initialize","response":{}}}`)
	messages := decodeJSONLines(t, stdin.String())
	uuid, ok := messages[len(messages)-1]["uuid"].(string)
	if !ok || uuid == "" {
		t.Fatalf("missing prompt UUID: %+v", messages)
	}
	if got := r.BackgroundOnly(); got != (SupportedValue{Supported: true}) {
		t.Fatalf("active reply BackgroundOnly = %+v", got)
	}
	runtime.HandleLine(`{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"task1"}]}`)
	runtime.HandleLine(`{"type":"result","subtype":"success","result":"done","user_message_uuids":["` + uuid + `"]}`)
	if got := r.BackgroundOnly(); got != (SupportedValue{Value: true, Supported: true}) {
		t.Fatalf("background work BackgroundOnly = %+v", got)
	}
	if got := r.PromptRunning(); got != (SupportedValue{}) {
		t.Fatalf("Claude PromptRunning = %+v", got)
	}
	// Process completion overrides the last positive transport observation.
	close(r.done)
	if got := r.BackgroundOnly(); got != (SupportedValue{Supported: true}) {
		t.Fatalf("finished BackgroundOnly = %+v", got)
	}
	if err := runtime.Stop(); err != nil {
		t.Fatal(err)
	}
}

func waitSupportedValue(t *testing.T, read func() SupportedValue, want SupportedValue) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if read() == want {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("state = %+v, want %+v", read(), want)
}
