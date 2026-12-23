// Tests for the Grafana-local patch to the Claude stream-json runtime: permission
// prompts surface the tool input when Claude sends no description, each result asks for
// the context window, and the first message carries the images. Not in upstream
// github.com/grafana/a3.
package claude

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/grafana/a3/internal/providers"
)

func capturePermissionInteraction(t *testing.T, line string) Interaction {
	interaction, _ := capturePermissionInteractionStdin(t, line)
	return interaction
}

func capturePermissionInteractionStdin(
	t *testing.T,
	line string,
) (Interaction, *bytes.Buffer) {
	t.Helper()
	stdin := &bytes.Buffer{}
	captured := make([]Interaction, 0, 1)
	runtime := NewRuntime(nopWriteCloser{stdin}, RuntimeConfig{}, RuntimeCallbacks{
		Interaction: func(interaction Interaction) {
			captured = append(captured, interaction)
		},
	})
	runtime.HandleLine(line)
	if len(captured) != 1 {
		t.Fatalf("got %d interactions, want 1", len(captured))
	}
	return captured[0], stdin
}

type nopWriteCloser struct{ *bytes.Buffer }

func (nopWriteCloser) Close() error { return nil }

func TestPermissionPromptSurfacesToolInput(t *testing.T) {
	interaction := capturePermissionInteraction(
		t,
		`{"type":"control_request","request_id":"perm-1","request":{"subtype":"can_use_tool","tool_name":"Grep","input":{"pattern":"TODO"}}}`,
	)
	if interaction.Title != "Grep" {
		t.Fatalf("title = %q, want Grep", interaction.Title)
	}
	if interaction.Prompt != `{"pattern":"TODO"}` {
		t.Fatalf("prompt = %q, want the tool input JSON", interaction.Prompt)
	}
}

func TestPermissionPromptPrefersProviderDescription(t *testing.T) {
	interaction := capturePermissionInteraction(
		t,
		`{"type":"control_request","request_id":"perm-2","request":{"subtype":"can_use_tool","tool_name":"Grep","input":{"pattern":"TODO"},"description":"Find TODOs"}}`,
	)
	if interaction.Prompt != "Find TODOs" {
		t.Fatalf("prompt = %q, want the provider description", interaction.Prompt)
	}
}

func TestABashPromptIsTheCommandNotItsDescription(t *testing.T) {
	interaction := capturePermissionInteraction(
		t,
		`{"type":"control_request","request_id":"perm-5","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"rm -rf build","description":"Clean the build"},"title":"Clean the build","display_name":"Shell","description":"Clean the build"}}`,
	)
	if interaction.Prompt != "rm -rf build" {
		t.Fatalf("prompt = %q, want the command the user approves", interaction.Prompt)
	}
	if interaction.Command != "rm -rf build" {
		t.Fatalf("command = %q, want the command, whatever the display name", interaction.Command)
	}
}

func TestALongBashCommandStaysWholeInItsPrompt(t *testing.T) {
	command := "echo " + strings.Repeat("x", 4096)
	interaction := capturePermissionInteraction(
		t,
		`{"type":"control_request","request_id":"perm-6","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"`+command+`"}}}`,
	)
	if interaction.Prompt != command {
		t.Fatalf("prompt has %d bytes, want the whole %d-byte command", len(interaction.Prompt), len(command))
	}
}

func TestCallerQuestionCancelDoesNotInterruptTheTurn(t *testing.T) {
	interaction, stdin := capturePermissionInteractionStdin(
		t,
		`{"type":"control_request","request_id":"ask-1","request":{"subtype":"can_use_tool","tool_name":"AskUserQuestion","input":{"question":"Which strategy?"}}}`,
	)
	if interaction.Kind != "selection" {
		t.Fatalf("kind = %q, want selection", interaction.Kind)
	}
	if err := interaction.Respond(t.Context(), Response{Cancel: true}); err != nil {
		t.Fatalf("Respond() error = %v", err)
	}
	var reply struct {
		Response struct {
			Response map[string]any `json:"response"`
		} `json:"response"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(stdin.Bytes()), &reply); err != nil {
		t.Fatalf("decode cancel response: %v", err)
	}
	if reply.Response.Response["behavior"] != "deny" {
		t.Fatalf("behavior = %v, want deny", reply.Response.Response["behavior"])
	}
	if _, ok := reply.Response.Response["interrupt"]; ok {
		t.Fatalf("cancel of a caller question must not interrupt: %v", reply.Response.Response)
	}
}

func TestPermissionCancelStillInterruptsTheTurn(t *testing.T) {
	interaction, stdin := capturePermissionInteractionStdin(
		t,
		`{"type":"control_request","request_id":"perm-9","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"date"}}}`,
	)
	if err := interaction.Respond(t.Context(), Response{Cancel: true}); err != nil {
		t.Fatalf("Respond() error = %v", err)
	}
	var reply struct {
		Response struct {
			Response map[string]any `json:"response"`
		} `json:"response"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(stdin.Bytes()), &reply); err != nil {
		t.Fatalf("decode cancel response: %v", err)
	}
	if reply.Response.Response["interrupt"] != true {
		t.Fatalf("permission cancel must keep interrupt semantics: %v", reply.Response.Response)
	}
}

func TestPermissionPromptFallsBackOnOversizedInput(t *testing.T) {
	interaction := capturePermissionInteraction(
		t,
		`{"type":"control_request","request_id":"perm-3","request":{"subtype":"can_use_tool","tool_name":"Write","input":{"content":"`+strings.Repeat("x", 4096)+`"}}}`,
	)
	if interaction.Prompt != "Allow Write?" {
		t.Fatalf("prompt = %q, want the generic fallback", interaction.Prompt)
	}
}

func TestALongPlanStaysWithItsPrompt(t *testing.T) {
	plan := "# Plan\\n\\n" + strings.Repeat("1. Write the file.\\n", 300)
	interaction := capturePermissionInteraction(
		t,
		`{"type":"control_request","request_id":"perm-4","request":{"subtype":"can_use_tool","tool_name":"ExitPlanMode","input":{"plan":"`+plan+`"}}}`,
	)
	if interaction.Prompt != "Allow ExitPlanMode?" {
		t.Fatalf("prompt = %q, want the generic fallback for input past the bound", interaction.Prompt)
	}
	if !strings.HasPrefix(interaction.Plan, "# Plan\n\n1. Write the file.") || len(interaction.Plan) < 2048 {
		t.Fatalf("plan = %q, want the whole plan", interaction.Plan[:min(len(interaction.Plan), 60)])
	}
}

// closeCounter records whether the runtime closed the input.
type closeCounter struct {
	bytes.Buffer
	closed int
}

func (c *closeCounter) Close() error { c.closed++; return nil }

func TestResultAsksForTheContextWindowBeforeTheInputCloses(t *testing.T) {
	stdin := &closeCounter{}
	var reports []providers.ContextUsage
	runtime := NewRuntime(stdin, RuntimeConfig{Prompt: "hi"}, RuntimeCallbacks{
		ContextUsage: func(usage providers.ContextUsage) { reports = append(reports, usage) },
	})
	if err := runtime.Start(); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	runtime.HandleLine(`{"type":"control_response","response":{"subtype":"success","request_id":"a3-initialize"}}`)
	if err := runtime.FinishInput(); err != nil {
		t.Fatalf("FinishInput() error = %v", err)
	}

	runtime.HandleLine(`{"type":"result","subtype":"success"}`)
	if !strings.Contains(stdin.String(), `"subtype":"get_context_usage"`) {
		t.Fatalf("stdin = %q, want a get_context_usage request", stdin.String())
	}
	if stdin.closed != 0 {
		t.Fatal("the input closed before Claude Code answered")
	}

	runtime.HandleLine(`{"type":"control_response","response":{"subtype":"success","request_id":"a3-context-usage","response":{"totalTokens":30183,"maxTokens":1000000,"categories":[` +
		`{"id":"system_prompt","tokens":2899,"kind":"used"},{"id":"mcp_tools_deferred","tokens":97024,"kind":"deferred"},` +
		`{"id":"messages","tokens":10,"kind":"used"},{"id":"free_space","tokens":936817,"kind":"free"}]}}}`)
	want := []providers.ContextUsage{{Used: 30183, Limit: 1000000, Categories: []providers.ContextCategory{
		{ID: "system_prompt", Tokens: 2899}, {ID: "messages", Tokens: 10},
	}}}
	if !reflect.DeepEqual(reports, want) {
		t.Fatalf("reports = %+v, want %+v", reports, want)
	}
	if stdin.closed != 1 {
		t.Fatalf("closed %d times after the answer, want 1", stdin.closed)
	}
}

func TestTheContextReportCarriesThePromptCacheLifetime(t *testing.T) {
	for _, tc := range []struct {
		name  string
		usage string
		want  time.Duration
	}{
		{"a subscription writes the one-hour cache", `{"cache_creation":{"ephemeral_1h_input_tokens":812,"ephemeral_5m_input_tokens":0}}`, time.Hour},
		{"an API key writes the five-minute cache", `{"cache_creation":{"ephemeral_1h_input_tokens":0,"ephemeral_5m_input_tokens":812}}`, 5 * time.Minute},
		{"a request the cache served whole writes none", `{"cache_read_input_tokens":40000,"cache_creation":{"ephemeral_1h_input_tokens":0,"ephemeral_5m_input_tokens":0}}`, 0},
		{"an older Claude Code reports no split", `{"input_tokens":3}`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reports []providers.ContextUsage
			runtime := NewRuntime(&closeCounter{}, RuntimeConfig{Prompt: "hi"}, RuntimeCallbacks{
				ContextUsage: func(usage providers.ContextUsage) { reports = append(reports, usage) },
			})
			if err := runtime.Start(); err != nil {
				t.Fatalf("Start() error = %v", err)
			}
			runtime.HandleLine(`{"type":"control_response","response":{"subtype":"success","request_id":"a3-initialize"}}`)
			runtime.HandleLine(`{"type":"result","subtype":"success","usage":` + tc.usage + `}`)
			runtime.HandleLine(`{"type":"control_response","response":{"subtype":"success","request_id":"a3-context-usage","response":{"totalTokens":300,"maxTokens":1000}}}`)
			if len(reports) != 1 || reports[0].PromptCacheTTL != tc.want {
				t.Fatalf("reports = %+v, want one with PromptCacheTTL %v", reports, tc.want)
			}
		})
	}
}

func TestAnUnansweredContextRequestDoesNotHoldTheInputOpen(t *testing.T) {
	previous := contextUsageTimeout
	contextUsageTimeout = time.Millisecond
	t.Cleanup(func() { contextUsageTimeout = previous })
	stdin := &closeCounter{}
	closed := make(chan struct{})
	runtime := NewRuntime(stdin, RuntimeConfig{Prompt: "hi"}, RuntimeCallbacks{
		ContextUsage: func(providers.ContextUsage) {},
	})
	_ = runtime.Start()
	runtime.HandleLine(`{"type":"control_response","response":{"subtype":"success","request_id":"a3-initialize"}}`)
	_ = runtime.FinishInput()
	runtime.HandleLine(`{"type":"result","subtype":"success"}`)
	go func() {
		for {
			runtime.mu.Lock()
			done := runtime.closed
			runtime.mu.Unlock()
			if done {
				close(closed)
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("the input stayed open without an answer")
	}
}

func TestParseKeepsAPlainTextUserRecordOutOfTheReply(t *testing.T) {
	record := `{"type":"user","message":{"role":"user","content":"This session is being continued from a previous conversation."},"session_id":"s1","isSynthetic":true}`
	event := Parse(record)
	if !event.Recognized {
		t.Fatal("a plain text user record was not recognized, so its JSON would reach the reply")
	}
	if len(event.Text) != 0 || len(event.Activities) != 0 {
		t.Fatalf("event = %+v, want no text and no activity", event)
	}
}

func TestASystemRecordWithATextMessageStaysOutOfTheReply(t *testing.T) {
	record := `{"type":"system","subtype":"permission_denied","tool_name":"Bash","tool_use_id":"toolu_1","decision_reason_type":"classifier","message":"The classifier gave no verdict for Bash.","session_id":"s1"}`
	event := Parse(record)
	if !event.Recognized {
		t.Fatal("a system record with a text message was not recognized, so its JSON would reach the reply")
	}
	if len(event.Text) != 0 || len(event.Activities) != 0 || len(event.Threads) != 0 {
		t.Fatalf("event = %+v, want no text, activity or thread", event)
	}
}

func TestTheFirstMessageCarriesTheImagesAfterItsText(t *testing.T) {
	stdin := &bytes.Buffer{}
	runtime := NewRuntime(nopWriteCloser{stdin}, RuntimeConfig{
		Prompt: "What is this?",
		Images: []providers.Image{{MediaType: "image/png", Data: "cG5n"}},
	}, RuntimeCallbacks{})
	if err := runtime.Start(); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	if err := runtime.Send(t.Context(), "and this?"); err != nil {
		t.Fatalf("Send() error = %v", err)
	}
	runtime.HandleLine(`{"type":"control_response","response":{"subtype":"success","request_id":"a3-initialize"}}`)

	lines := strings.Split(strings.TrimSpace(stdin.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("got %d lines, want initialize and two messages: %q", len(lines), stdin.String())
	}
	var first, queued struct {
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &first); err != nil {
		t.Fatal(err)
	}
	want := `[{"type":"text","text":"What is this?"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"cG5n"}}]`
	var got, wanted any
	if err := json.Unmarshal(first.Message.Content, &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(want), &wanted); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, wanted) {
		t.Fatalf("first content = %s, want %s", first.Message.Content, want)
	}
	if err := json.Unmarshal([]byte(lines[2]), &queued); err != nil {
		t.Fatal(err)
	}
	if string(queued.Message.Content) != `"and this?"` {
		t.Fatalf("a later message = %s, want plain text", queued.Message.Content)
	}
}

func TestTheFirstMessageEndsWithTheSkillCommandBlock(t *testing.T) {
	for _, tc := range []struct {
		name   string
		images []providers.Image
		want   string
	}{
		{
			name: "text only",
			want: `[{"type":"text","text":"ok, merged. /wrap-up-thread"},{"type":"text","text":"/wrap-up-thread"}]`,
		},
		{
			name:   "after the images",
			images: []providers.Image{{MediaType: "image/png", Data: "cG5n"}},
			want: `[{"type":"text","text":"ok, merged. /wrap-up-thread"},` +
				`{"type":"image","source":{"type":"base64","media_type":"image/png","data":"cG5n"}},` +
				`{"type":"text","text":"/wrap-up-thread"}]`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdin := &bytes.Buffer{}
			runtime := NewRuntime(nopWriteCloser{stdin}, RuntimeConfig{
				Prompt: "ok, merged. /wrap-up-thread", Images: tc.images, SkillCommand: "/wrap-up-thread",
			}, RuntimeCallbacks{})
			if err := runtime.Start(); err != nil {
				t.Fatalf("Start() error = %v", err)
			}
			if err := runtime.Send(t.Context(), "and /wrap-up-thread again"); err != nil {
				t.Fatalf("Send() error = %v", err)
			}
			runtime.HandleLine(`{"type":"control_response","response":{"subtype":"success","request_id":"a3-initialize"}}`)

			lines := strings.Split(strings.TrimSpace(stdin.String()), "\n")
			if len(lines) != 3 {
				t.Fatalf("got %d lines, want initialize and two messages: %q", len(lines), stdin.String())
			}
			var first, queued struct {
				Message struct {
					Content json.RawMessage `json:"content"`
				} `json:"message"`
			}
			if err := json.Unmarshal([]byte(lines[1]), &first); err != nil {
				t.Fatal(err)
			}
			var got, wanted any
			if err := json.Unmarshal(first.Message.Content, &got); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(tc.want), &wanted); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, wanted) {
				t.Fatalf("first content = %s, want %s", first.Message.Content, tc.want)
			}
			if err := json.Unmarshal([]byte(lines[2]), &queued); err != nil {
				t.Fatal(err)
			}
			if string(queued.Message.Content) != `"and /wrap-up-thread again"` {
				t.Fatalf("a later message = %s, want plain text without the command block", queued.Message.Content)
			}
		})
	}
}

func TestAPromptWithoutASkillCommandStaysPlainText(t *testing.T) {
	stdin := &bytes.Buffer{}
	runtime := NewRuntime(nopWriteCloser{stdin}, RuntimeConfig{Prompt: "hello"}, RuntimeCallbacks{})
	if err := runtime.Start(); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	runtime.HandleLine(`{"type":"control_response","response":{"subtype":"success","request_id":"a3-initialize"}}`)
	lines := strings.Split(strings.TrimSpace(stdin.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want initialize and the prompt: %q", len(lines), stdin.String())
	}
	var first struct {
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &first); err != nil {
		t.Fatal(err)
	}
	if string(first.Message.Content) != `"hello"` {
		t.Fatalf("content = %s, want plain text", first.Message.Content)
	}
}

func planExitReply(t *testing.T, config RuntimeConfig, tool string) map[string]any {
	t.Helper()
	stdin := &bytes.Buffer{}
	var captured Interaction
	runtime := NewRuntime(nopWriteCloser{stdin}, config, RuntimeCallbacks{
		Interaction: func(interaction Interaction) { captured = interaction },
	})
	runtime.HandleLine(`{"type":"control_request","request_id":"plan-1","request":{"subtype":"can_use_tool","tool_name":"` + tool + `","input":{"plan":"1. Write the file."}}}`)
	if err := captured.Respond(t.Context(), Response{ChoiceIDs: []string{"allow"}}); err != nil {
		t.Fatalf("Respond() error = %v", err)
	}
	var reply struct {
		Response struct {
			Response map[string]any `json:"response"`
		} `json:"response"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(stdin.Bytes()), &reply); err != nil {
		t.Fatalf("decode allow response: %v", err)
	}
	return reply.Response.Response
}

func TestApprovedPlanContinuesInTheChosenMode(t *testing.T) {
	reply := planExitReply(t, RuntimeConfig{PlanExitPermissionMode: "acceptEdits"}, "ExitPlanMode")
	want := []any{map[string]any{"type": "setMode", "mode": "acceptEdits", "destination": "session"}}
	if !reflect.DeepEqual(reply["updatedPermissions"], want) {
		t.Fatalf("updatedPermissions = %v, want %v", reply["updatedPermissions"], want)
	}

	if other := planExitReply(t, RuntimeConfig{PlanExitPermissionMode: "acceptEdits"}, "Write"); other["updatedPermissions"] != nil {
		t.Fatalf("another tool must not change the mode: %v", other)
	}
	if unset := planExitReply(t, RuntimeConfig{}, "ExitPlanMode"); unset["updatedPermissions"] != nil {
		t.Fatalf("no chosen mode must leave the mode to Claude Code: %v", unset)
	}
}

func TestASubagentResultShowsItsReportText(t *testing.T) {
	content := []any{map[string]any{"type": "text", "text": "<tools-used-before-summary>Bash</tools-used-before-summary>\n\n" +
		"[Subagent hand-back] The text below is the final report of a subagent. The report follows:\n" +
		"  sub-check-7\n  second line\nagentId: a1 (use SendMessage)\n<usage>subagent_tokens: 1</usage>"}}
	if got := toolResultText(content); got != "sub-check-7\nsecond line" {
		t.Fatalf("toolResultText() = %q, want the report alone", got)
	}
	plain := []any{map[string]any{"type": "text", "text": "a"}, map[string]any{"type": "text", "text": "b"}}
	if got := toolResultText(plain); got != "a\nb" {
		t.Fatalf("toolResultText(plain) = %q, want the joined text", got)
	}
	image := []any{map[string]any{"type": "image", "source": map[string]any{}}}
	if got := toolResultText(image); !reflect.DeepEqual(got, image) {
		t.Fatalf("toolResultText(image) = %#v, want the content unchanged", got)
	}
	if got := toolResultText("ok"); got != "ok" {
		t.Fatalf("toolResultText(string) = %#v", got)
	}
}

func TestADenialWithFeedbackGivesClaudeTheUsersReason(t *testing.T) {
	interaction, stdin := capturePermissionInteractionStdin(
		t,
		`{"type":"control_request","request_id":"perm-10","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"make deploy"}}}`,
	)
	if !interaction.Feedback {
		t.Fatal("a permission prompt takes feedback")
	}
	if err := interaction.Respond(t.Context(), Response{ChoiceIDs: []string{"deny"}, Feedback: "use the staging script"}); err != nil {
		t.Fatalf("Respond() error = %v", err)
	}
	var reply struct {
		Response struct {
			Response map[string]any `json:"response"`
		} `json:"response"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(stdin.Bytes()), &reply); err != nil {
		t.Fatalf("decode deny response: %v", err)
	}
	want := map[string]any{"behavior": "deny", "message": "The user declined this tool call and said:\nuse the staging script"}
	if !reflect.DeepEqual(reply.Response.Response, want) {
		t.Fatalf("response = %v, want %v", reply.Response.Response, want)
	}
}

func TestACallerQuestionTakesNoFeedback(t *testing.T) {
	interaction := capturePermissionInteraction(
		t,
		`{"type":"control_request","request_id":"ask-2","request":{"subtype":"can_use_tool","tool_name":"AskUserQuestion","input":{"question":"Which?"}}}`,
	)
	if interaction.Feedback {
		t.Fatal("a question is answered, not denied with feedback")
	}
}

func TestBashApprovalShowsTheWholeRawCommand(t *testing.T) {
	for _, command := range []string{"date", "  printf 'hello\\n'\n", "echo " + strings.Repeat("x", 4096)} {
		t.Run(command[:min(12, len(command))], func(t *testing.T) {
			input := map[string]any{"command": command, "description": "A harmless description"}
			line, err := json.Marshal(map[string]any{"type": "control_request", "request_id": "raw-command", "request": map[string]any{"subtype": "can_use_tool", "tool_name": "Bash", "display_name": "Shell", "title": "Short title", "description": "Different description", "input": input}})
			if err != nil {
				t.Fatal(err)
			}
			interaction, stdin := capturePermissionInteractionStdin(t, string(line))
			if interaction.Prompt != command || interaction.Title != "Shell" {
				t.Fatalf("approval = %q / %q, want Shell / whole raw command (%d bytes)", interaction.Title, interaction.Prompt, len(command))
			}
			if err := interaction.Respond(t.Context(), Response{ChoiceIDs: []string{"allow"}}); err != nil {
				t.Fatal(err)
			}
			var reply struct {
				Response struct {
					Response struct {
						UpdatedInput map[string]any `json:"updatedInput"`
					} `json:"response"`
				} `json:"response"`
			}
			if err := json.Unmarshal(stdin.Bytes(), &reply); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(reply.Response.Response.UpdatedInput, input) {
				t.Fatalf("approved input = %#v, want original %#v", reply.Response.Response.UpdatedInput, input)
			}
		})
	}
}

func TestBashApprovalWithoutACommandKeepsItsDescription(t *testing.T) {
	for _, input := range []string{`{}`, `{"command":""}`, `{"command":"  "}`, `{"command":42}`} {
		interaction := capturePermissionInteraction(t, `{"type":"control_request","request_id":"missing","request":{"subtype":"can_use_tool","tool_name":"Bash","description":"Explain the action","input":`+input+`}}`)
		if interaction.Prompt != "Explain the action" {
			t.Fatalf("prompt = %q", interaction.Prompt)
		}
	}
}
