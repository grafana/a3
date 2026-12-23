// Tests for Grafana-local Pi extension output, compaction lifecycle, command-only
// prompts, set_model/thinking, navigate, and Stop clear_queue.

package pi

import (
	"encoding/json"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestExtensionUIRequestsNotifyStatusWidgetAndEditorText(t *testing.T) {
	var notices []SystemNoticeEvent
	var statuses []ExtensionStatusEvent
	var widgets []ExtensionWidgetEvent
	var editorTexts []string

	runtime := NewRuntime(&lineInput{lines: make(chan string, 16)}, RuntimeCallbacks{
		SystemNotice:    func(e SystemNoticeEvent) { notices = append(notices, e) },
		ExtensionStatus: func(e ExtensionStatusEvent) { statuses = append(statuses, e) },
		ExtensionWidget: func(e ExtensionWidgetEvent) { widgets = append(widgets, e) },
		EditorText:      func(s string) { editorTexts = append(editorTexts, s) },
	})

	runtime.HandleLine(`{"type":"extension_ui_request","id":"1","method":"notify","message":"\u001b[33mCompacted!\u001b[0m","notifyType":"warning"}`)
	runtime.HandleLine(`{"type":"extension_ui_request","id":"2","method":"setStatus","statusKey":"ctx","statusText":"\u001b[32m72% used\u001b[0m\nnext"}`)
	runtime.HandleLine(`{"type":"extension_ui_request","id":"3","method":"setStatus","statusKey":"ctx"}`)
	runtime.HandleLine(`{"type":"extension_ui_request","id":"4","method":"setWidget","widgetKey":"w1","widgetLines":["\u001b[1mHeader\u001b[0m","Body"],"widgetPlacement":"belowEditor"}`)
	runtime.HandleLine(`{"type":"extension_ui_request","id":"5","method":"setWidget","widgetKey":"w1"}`)
	runtime.HandleLine(`{"type":"extension_ui_request","id":"6","method":"set_editor_text","text":"draft prompt"}`)
	runtime.HandleLine(`{"type":"extension_error","extensionPath":"/u/.pi/extensions/auto-compact/index.ts","event":"agent_end","error":"\u001b[31mboom\u001b[0m"}`)
	runtime.HandleLine(`{"type":"message_end","message":{"role":"custom","customType":"auto-compact","content":"\u001b[36mTrimmed 14 messages\u001b[0m","display":true}}`)
	runtime.HandleLine(`{"type":"message_end","message":{"role":"custom","customType":"hidden","content":"secret","display":false}}`)

	if len(notices) != 3 {
		t.Fatalf("notices = %+v, want 3 (notify, extension_error, visible custom)", notices)
	}
	if notices[0].Source != "notify" || notices[0].Level != "warning" || notices[0].Message != "Compacted!" {
		t.Fatalf("notify = %+v", notices[0])
	}
	if notices[1].Source != "extension_error" || notices[1].Level != "error" || notices[1].Title != "auto-compact failed during agent_end" || notices[1].Message != "boom" {
		t.Fatalf("extension_error = %+v", notices[1])
	}
	if notices[2].Source != "custom_message" || notices[2].CustomType != "auto-compact" || notices[2].Message != "Trimmed 14 messages" {
		t.Fatalf("custom_message = %+v", notices[2])
	}
	if len(statuses) != 2 || statuses[0].Key != "ctx" || statuses[0].Text != "72% used next" || statuses[1].Text != "" {
		t.Fatalf("statuses = %+v", statuses)
	}
	if len(widgets) != 2 || widgets[0].Key != "w1" || widgets[0].Placement != "belowEditor" || len(widgets[0].Lines) != 2 || widgets[0].Lines[0] != "Header" || len(widgets[1].Lines) != 0 {
		t.Fatalf("widgets = %+v", widgets)
	}
	if len(editorTexts) != 1 || editorTexts[0] != "draft prompt" {
		t.Fatalf("editorTexts = %+v", editorTexts)
	}
}

func TestCommandOnlyExtensionPromptCompletesWithoutAgentSettled(t *testing.T) {
	runtime, input, failed := startTurn(t, TurnStart{Prompt: "/my-ext-cmd"})
	prompt := expect(t, input, "prompt")
	answer(runtime, prompt, true, `{"disposition":"handled"}`)

	state := expect(t, input, "get_state")
	answer(runtime, state, true, `{"sessionId":"s1"}`)
	if !runtime.Completed() {
		t.Fatal("command-only prompt did not complete")
	}
	if errs := failed.list(); len(errs) != 0 {
		t.Fatalf("unexpected failures: %v", errs)
	}
}

func TestOverflowCompactionRecoversFromAssistantError(t *testing.T) {
	// Exercise the exact Pi 1.8.0 event order: agent_end arrives with
	// willRetry:false BEFORE overflow compaction starts, and get_state reports
	// isStreaming:true until agent_settled after recovery. ReadEntries must
	// re-read entries at final settlement so the recovered reply's leaf is kept.
	input := &lineInput{lines: make(chan string, 12)}
	failed := &failures{}
	var compactions []CompactionEvent
	var texts []string
	runtime := NewRuntime(input, RuntimeCallbacks{
		Error:      failed.add,
		Compaction: func(e CompactionEvent) { compactions = append(compactions, e) },
		Text:       func(s string) { texts = append(texts, s) },
	})
	if err := runtime.Start(TurnStart{Prompt: "Continue", ReadEntries: true}); err != nil {
		t.Fatal(err)
	}
	if err := runtime.FinishInput(); err != nil {
		t.Fatal(err)
	}
	answer(runtime, expect(t, input, "get_entries"), true, `{"entries":[],"leafId":"e0"}`)
	answer(runtime, expect(t, input, "prompt"), true, `{"disposition":"started"}`)
	runtime.HandleLine(`{"type":"agent_start"}`)
	runtime.HandleLine(`{"type":"message_end","message":{"role":"assistant","content":[],"stopReason":"error","errorMessage":"context length exceeded"}}`)
	if errs := failed.list(); len(errs) != 0 {
		t.Fatalf("failed prematurely before overflow compaction: %v", errs)
	}
	// Pi 1.8.0 emits agent_end with willRetry:false before _checkCompaction runs.
	runtime.HandleLine(`{"type":"agent_end","messages":[],"willRetry":false}`)
	answer(runtime, expect(t, input, "get_entries"), true, `{"entries":[{"id":"u1","parentId":"e0","type":"message","message":{"role":"user"}},{"id":"err1","parentId":"u1","type":"message","message":{"role":"assistant"}}],"leafId":"err1"}`)
	answer(runtime, expect(t, input, "get_state"), true, `{"sessionId":"s1","isStreaming":true}`)

	runtime.HandleLine(`{"type":"compaction_start","reason":"overflow"}`)
	runtime.HandleLine(`{"type":"compaction_end","reason":"overflow","willRetry":true,"result":{"summary":"Short summary","tokensBefore":180000,"estimatedTokensAfter":24000}}`)
	runtime.HandleLine(`{"type":"agent_start"}`)
	runtime.HandleLine(`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"Recovered!"}],"stopReason":"stop"}}`)
	runtime.HandleLine(`{"type":"agent_end","messages":[],"willRetry":false}`)
	// Pi is still wrapping up until agent_settled; get_state stays busy once, then settles.
	answer(runtime, expect(t, input, "get_entries"), true, `{"entries":[{"id":"u1","parentId":"e0","type":"message","message":{"role":"user"}},{"id":"ok1","parentId":"u1","type":"message","message":{"role":"assistant"}}],"leafId":"ok1"}`)
	answer(runtime, expect(t, input, "get_state"), true, `{"sessionId":"s1","isStreaming":true}`)

	runtime.HandleLine(`{"type":"agent_settled","aborted":false}`)
	finalEntries := expect(t, input, "get_entries")
	answer(runtime, finalEntries, true, `{"entries":[{"id":"u1","parentId":"e0","type":"message","message":{"role":"user"}},{"id":"ok1","parentId":"u1","type":"message","message":{"role":"assistant"}}],"leafId":"ok1"}`)
	answer(runtime, expect(t, input, "get_state"), true, `{"sessionId":"s1","isStreaming":false}`)

	if !runtime.Completed() {
		t.Fatal("turn did not complete after overflow recovery")
	}
	if errs := failed.list(); len(errs) != 0 {
		t.Fatalf("unexpected failures: %v", errs)
	}
	if len(compactions) != 2 || compactions[0].Status != "running" || compactions[1].Status != "completed" || compactions[1].TokensBefore != 180000 || compactions[1].TokensAfter != 24000 || compactions[1].Summary != "Short summary" {
		t.Fatalf("compactions = %+v", compactions)
	}
	if len(texts) != 1 || texts[0] != "Recovered!" {
		t.Fatalf("texts = %+v", texts)
	}
}

func TestTurnStartAppliesNavigateModelAndThinkingInOrder(t *testing.T) {
	input := &lineInput{lines: make(chan string, 12)}
	failed := &failures{}
	var statuses []ExtensionStatusEvent
	runtime := NewRuntime(input, RuntimeCallbacks{
		Error:           failed.add,
		ExtensionStatus: func(e ExtensionStatusEvent) { statuses = append(statuses, e) },
	})
	if err := runtime.Start(TurnStart{
		Prompt:          "Branch reply",
		NavigateTo:      "e2",
		NavigateCommand: "__grafana_tree",
		SetModel:        "openrouter/anthropic/claude-sonnet-4",
		ThinkingLevel:   "high",
		ReadEntries:     true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := runtime.FinishInput(); err != nil {
		t.Fatal(err)
	}

	nav := expect(t, input, "prompt")
	if !strings.HasPrefix(nav.Message, "/__grafana_tree ") || !strings.Contains(nav.Message, `"targetId":"e2"`) {
		t.Fatalf("navigate prompt = %+v", nav)
	}
	// Internal __grafana_tree reports its result via reserved setStatus key, which must not leak to user status strip.
	runtime.HandleLine(`{"type":"extension_ui_request","id":"nav-1","method":"setStatus","statusKey":"__grafana_tree_result","statusText":"{\"ok\":true,\"op\":\"navigate\",\"leafId\":\"e2\"}"}`)
	answer(runtime, nav, true, `{"disposition":"handled"}`)

	models := expect(t, input, "get_available_models")
	answer(runtime, models, true, `{"models":[{"provider":"openrouter","id":"anthropic/claude-sonnet-4"}]}`)

	setModelLine := <-input.lines
	var setModel struct {
		ID       string `json:"id"`
		Type     string `json:"type"`
		Provider string `json:"provider"`
		ModelID  string `json:"modelId"`
	}
	if err := json.Unmarshal([]byte(setModelLine), &setModel); err != nil {
		t.Fatal(err)
	}
	if setModel.Type != "set_model" || setModel.Provider != "openrouter" || setModel.ModelID != "anthropic/claude-sonnet-4" {
		t.Fatalf("set_model = %s", setModelLine)
	}
	answer(runtime, piCommand{ID: setModel.ID, Type: setModel.Type}, true, `{}`)

	thinkingLine := <-input.lines
	var thinking struct {
		ID    string `json:"id"`
		Type  string `json:"type"`
		Level string `json:"level"`
	}
	if err := json.Unmarshal([]byte(thinkingLine), &thinking); err != nil {
		t.Fatal(err)
	}
	if thinking.Type != "set_thinking_level" || thinking.Level != "high" {
		t.Fatalf("set_thinking_level = %s", thinkingLine)
	}
	answer(runtime, piCommand{ID: thinking.ID, Type: thinking.Type}, true, `{}`)

	answer(runtime, expect(t, input, "get_entries"), true, `{"entries":[],"leafId":"e2"}`)
	prompt := expect(t, input, "prompt")
	if prompt.Message != "Branch reply" {
		t.Fatalf("prompt = %+v", prompt)
	}
	answer(runtime, prompt, true, `{"disposition":"started"}`)
	runtime.HandleLine(`{"type":"agent_end","messages":[],"willRetry":false}`)
	answer(runtime, expect(t, input, "get_entries"), true, `{"entries":[],"leafId":"e5"}`)
	answer(runtime, expect(t, input, "get_state"), true, `{"sessionId":"s1"}`)

	if !runtime.Completed() || len(failed.list()) != 0 {
		t.Fatalf("completed=%v errs=%v", runtime.Completed(), failed.list())
	}
	if len(statuses) != 0 {
		t.Fatalf("internal __grafana_tree_result leaked to user statuses: %+v", statuses)
	}
}

func TestNavigateFailsOnExtensionErrorOrWrongLeaf(t *testing.T) {
	t.Run("extension_error with disposition handled", func(t *testing.T) {
		runtime, input, failed := startTurn(t, TurnStart{
			Prompt:          "Branch reply",
			NavigateTo:      "e2",
			NavigateCommand: "__grafana_tree",
			ReadEntries:     true,
		})
		nav := expect(t, input, "prompt")
		runtime.HandleLine(`{"type":"extension_error","extensionPath":"grafana-assistant.ts","event":"command","error":"Entry e2 not found"}`)
		answer(runtime, nav, true, `{"disposition":"handled"}`)
		if errs := failed.list(); len(errs) == 0 || !strings.Contains(errs[0].Error(), "Entry e2 not found") {
			t.Fatalf("expected navigate failure, got %v", errs)
		}
		select {
		case extra := <-input.lines:
			t.Fatalf("prompt must not be sent after failed navigate, got %s", extra)
		default:
		}
	})

	t.Run("missing result report fails", func(t *testing.T) {
		runtime, input, failed := startTurn(t, TurnStart{
			Prompt:          "Branch reply",
			NavigateTo:      "e2",
			NavigateCommand: "__grafana_tree",
		})
		nav := expect(t, input, "prompt")
		answer(runtime, nav, true, `{"disposition":"handled"}`)
		if errs := failed.list(); len(errs) == 0 || !strings.Contains(errs[0].Error(), "did not report a result") {
			t.Fatalf("expected missing result failure, got %v", errs)
		}
	})

	t.Run("leaf mismatch after get_entries fails", func(t *testing.T) {
		runtime, input, failed := startTurn(t, TurnStart{
			Prompt:          "Branch reply",
			NavigateTo:      "e2",
			NavigateCommand: "__grafana_tree",
			ReadEntries:     true,
		})
		nav := expect(t, input, "prompt")
		runtime.HandleLine(`{"type":"extension_ui_request","id":"nav-1","method":"setStatus","statusKey":"__grafana_tree_result","statusText":"{\"ok\":true,\"op\":\"navigate\",\"leafId\":\"e2\"}"}`)
		answer(runtime, nav, true, `{"disposition":"handled"}`)
		answer(runtime, expect(t, input, "get_entries"), true, `{"entries":[],"leafId":"e9"}`)
		if errs := failed.list(); len(errs) == 0 || !strings.Contains(errs[0].Error(), `expected session leaf "e2", got "e9"`) {
			t.Fatalf("expected leaf mismatch failure, got %v", errs)
		}
	})
}

func TestStopClearsQueueAndReportsDroppedMessages(t *testing.T) {
	input := &lineInput{lines: make(chan string, 8)}
	var notices []SystemNoticeEvent
	runtime := NewRuntime(input, RuntimeCallbacks{
		SystemNotice: func(e SystemNoticeEvent) { notices = append(notices, e) },
	})
	if err := runtime.Start(TurnStart{Prompt: "Working"}); err != nil {
		t.Fatal(err)
	}
	answer(runtime, expect(t, input, "prompt"), true, `{"disposition":"started"}`)

	done := make(chan error, 1)
	go func() { done <- runtime.Stop() }()

	clearCmd := expect(t, input, "clear_queue")
	answer(runtime, clearCmd, true, `{"steering":["follow this"],"followUp":["and that"]}`)

	abortCmd := expect(t, input, "abort")
	answer(runtime, abortCmd, true, `{}`)

	if err := <-done; err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	if len(notices) != 1 || notices[0].Source != "queue_cleared" || !strings.Contains(notices[0].Title, "2 queued messages") || !strings.Contains(notices[0].Message, "follow this") {
		t.Fatalf("notices = %+v", notices)
	}
}

func TestParseRecognizesExtensionUIRequestWithStringMessage(t *testing.T) {
	line := `{"type":"extension_ui_request","id":"ui-1","method":"notify","message":"hello","notifyType":"warning"}`
	parsed := Parse(line)
	if !parsed.Recognized {
		t.Fatalf("Parse did not recognize extension_ui_request with string message: %+v", parsed)
	}
	if len(parsed.Text) != 0 {
		t.Fatalf("extension_ui_request must not emit assistant text: %+v", parsed.Text)
	}
}

func TestNavigateAllowsModelAndThinkingChangesOnTargetBranch(t *testing.T) {
	t.Run("model_change and thinking_level_change appended on target leaf succeed", func(t *testing.T) {
		runtime, input, failed := startTurn(t, TurnStart{
			Prompt:          "Branch reply",
			NavigateTo:      "a1",
			NavigateCommand: "__grafana_tree",
			SetModel:        "anthropic/claude-sonnet-4-5",
			ThinkingLevel:   "high",
			ReadEntries:     true,
		})
		nav := expect(t, input, "prompt")
		runtime.HandleLine(`{"type":"extension_ui_request","id":"nav-1","method":"setStatus","statusKey":"__grafana_tree_result","statusText":"{\"ok\":true,\"op\":\"navigate\",\"leafId\":\"a1\"}"}`)
		answer(runtime, nav, true, `{"disposition":"handled"}`)

		answer(runtime, expect(t, input, "set_model"), true, `{}`)
		answer(runtime, expect(t, input, "set_thinking_level"), true, `{}`)
		answer(runtime, expect(t, input, "get_entries"), true, `{
			"leafId":"tl1",
			"entries":[
				{"id":"a1","parentId":"u1","type":"message"},
				{"id":"mc1","parentId":"a1","type":"model_change"},
				{"id":"tl1","parentId":"mc1","type":"thinking_level_change"}
			]
		}`)

		prompt := expect(t, input, "prompt")
		if prompt.Message != "Branch reply" {
			t.Fatalf("prompt = %+v", prompt)
		}
		answer(runtime, prompt, true, `{"disposition":"started"}`)
		runtime.HandleLine(`{"type":"agent_end","messages":[],"willRetry":false}`)
		answer(runtime, expect(t, input, "get_entries"), true, `{"entries":[],"leafId":"a2"}`)
		answer(runtime, expect(t, input, "get_state"), true, `{"sessionId":"s1"}`)

		if !runtime.Completed() || len(failed.list()) != 0 {
			t.Fatalf("completed=%v errs=%v", runtime.Completed(), failed.list())
		}
	})

	t.Run("root navigate followed by single model_change succeeds", func(t *testing.T) {
		runtime, input, failed := startTurn(t, TurnStart{
			Prompt:          "Restart from root",
			NavigateTo:      "u1",
			NavigateCommand: "__grafana_tree",
			SetModel:        "anthropic/claude-sonnet-4-5",
			ReadEntries:     true,
		})
		nav := expect(t, input, "prompt")
		runtime.HandleLine(`{"type":"extension_ui_request","id":"nav-1","method":"setStatus","statusKey":"__grafana_tree_result","statusText":"{\"ok\":true,\"op\":\"navigate\",\"leafId\":\"\"}"}`)
		answer(runtime, nav, true, `{"disposition":"handled"}`)

		answer(runtime, expect(t, input, "set_model"), true, `{}`)
		answer(runtime, expect(t, input, "get_entries"), true, `{
			"leafId":"mc1",
			"entries":[
				{"id":"mc1","parentId":"","type":"model_change"}
			]
		}`)

		prompt := expect(t, input, "prompt")
		if prompt.Message != "Restart from root" {
			t.Fatalf("prompt = %+v", prompt)
		}
		if len(failed.list()) != 0 {
			t.Fatalf("unexpected errors: %v", failed.list())
		}
	})

	t.Run("model_change on wrong branch still fails", func(t *testing.T) {
		runtime, input, failed := startTurn(t, TurnStart{
			Prompt:          "Branch reply",
			NavigateTo:      "a1",
			NavigateCommand: "__grafana_tree",
			SetModel:        "anthropic/claude-sonnet-4-5",
			ReadEntries:     true,
		})
		nav := expect(t, input, "prompt")
		runtime.HandleLine(`{"type":"extension_ui_request","id":"nav-1","method":"setStatus","statusKey":"__grafana_tree_result","statusText":"{\"ok\":true,\"op\":\"navigate\",\"leafId\":\"a1\"}"}`)
		answer(runtime, nav, true, `{"disposition":"handled"}`)
		answer(runtime, expect(t, input, "set_model"), true, `{}`)
		answer(runtime, expect(t, input, "get_entries"), true, `{
			"leafId":"mc1",
			"entries":[
				{"id":"mc1","parentId":"wrong-branch","type":"model_change"}
			]
		}`)
		if errs := failed.list(); len(errs) == 0 || !strings.Contains(errs[0].Error(), `expected session leaf "a1", got "mc1"`) {
			t.Fatalf("expected wrong-branch failure, got %v", errs)
		}
	})
}

type blockingInput struct {
	release chan struct{}
}

func (b blockingInput) Write(p []byte) (int, error) {
	<-b.release
	return len(p), nil
}

func (b blockingInput) Close() error { return nil }

func TestStopBoundsBlockedStdinWrite(t *testing.T) {
	input := blockingInput{release: make(chan struct{})}
	t.Cleanup(func() { close(input.release) })

	runtime := NewRuntime(input, RuntimeCallbacks{})
	start := time.Now()
	err := runtime.Stop()
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Stop() returned error %v, want nil on timeout", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("Stop() took %s on blocked stdin pipe; expected bounded timeout near %s", elapsed, stopClearQueueTimeout)
	}
}

func TestStopDoesNotLeakWorkerWhenWriteSucceedsWithoutReply(t *testing.T) {
	input := &lineInput{lines: make(chan string, 4)}
	rt := NewRuntime(input, RuntimeCallbacks{})
	if err := rt.Start(TurnStart{Prompt: "Working"}); err != nil {
		t.Fatal(err)
	}
	answer(rt, expect(t, input, "prompt"), true, `{"disposition":"started"}`)

	before := runtime.NumGoroutine()
	if err := rt.Stop(); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	expect(t, input, "clear_queue")
	// Worker goroutine must wake from ctx.Done() and exit without leaking or hanging.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() <= before {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("Stop() worker goroutine leaked: before=%d after=%d", before, runtime.NumGoroutine())
}
