package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/grafana/a3/internal/providers"
)

func TestRuntimeHandshakeSendsInitialUserMessage(t *testing.T) {
	t.Parallel()

	stdin := &runtimeWriter{}
	var events []providers.StreamEvent
	runtime := NewRuntime(stdin, RuntimeConfig{Prompt: "inspect the repository"}, RuntimeCallbacks{
		Event: func(event providers.StreamEvent) { events = append(events, event) },
	})
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	lines := runtimeLines(t, stdin.String())
	if len(lines) != 1 || lines[0]["type"] != "control_request" {
		t.Fatalf("initial lines = %#v, want initialize request", lines)
	}
	requestID := stringField(t, lines[0], "request_id")
	request := objectField(t, lines[0], "request")
	if request["subtype"] != "initialize" || request["hooks"] != nil {
		t.Fatalf("initialize request = %#v", request)
	}

	ack := fixtureLine(t, "initialize.jsonl", 1)
	ack = strings.Replace(ack, "fixture-init", requestID, 1)
	runtime.HandleLine(ack)
	lines = runtimeLines(t, stdin.String())
	if len(lines) != 2 {
		t.Fatalf("lines = %#v, want initialize then user", lines)
	}
	wantUser := map[string]any{
		"type": "user", "session_id": "", "parent_tool_use_id": nil,
		"message": map[string]any{"role": "user", "content": "inspect the repository"},
	}
	if !reflect.DeepEqual(lines[1], wantUser) {
		t.Fatalf("user message = %#v, want %#v", lines[1], wantUser)
	}

	runtime.HandleLine(`{"type":"stream_event","session_id":"session-1","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"hello"}}}`)
	if len(events) != 1 || events[0].Continuation != "session-1" || len(events[0].Text) != 1 || events[0].Text[0].Delta != "hello" {
		t.Fatalf("events = %#v", events)
	}
}

func TestRuntimeDefersPhysicalInputCloseUntilResult(t *testing.T) {
	t.Parallel()

	stdin := &runtimeWriter{}
	runtime := initializedRuntime(t, stdin, RuntimeConfig{Prompt: "hello"}, RuntimeCallbacks{})
	if err := runtime.FinishInput(); err != nil {
		t.Fatal(err)
	}
	if stdin.Closed() {
		t.Fatal("stdin closed while Claude could still issue a control request")
	}
	runtime.HandleLine(`{"type":"result","subtype":"success","session_id":"session-1","is_error":false,"result":"done"}`)
	if !stdin.Closed() {
		t.Fatal("stdin remains open after terminal result")
	}
	if !runtime.Completed() {
		t.Fatal("runtime does not report completion")
	}
}

func TestRuntimeIgnoresAlreadyClosedInputAfterSuccessfulResult(t *testing.T) {
	t.Parallel()

	stdin := &runtimeWriter{closeErr: os.ErrClosed}
	var protocolErr error
	runtime := initializedRuntime(t, stdin, RuntimeConfig{Prompt: "hello"}, RuntimeCallbacks{
		Error: func(err error) { protocolErr = err },
	})
	if err := runtime.FinishInput(); err != nil {
		t.Fatal(err)
	}
	runtime.HandleLine(`{"type":"result","subtype":"success","session_id":"session-1","is_error":false,"result":"done"}`)
	if protocolErr != nil {
		t.Fatalf("successful result reported protocol error: %v", protocolErr)
	}
	if !runtime.Completed() {
		t.Fatal("runtime does not report completion")
	}
}

func TestRuntimeWaitsForEverySubmittedTurnBeforeClosingInput(t *testing.T) {
	t.Parallel()

	stdin := &runtimeWriter{}
	runtime := initializedRuntime(t, stdin, RuntimeConfig{Prompt: "first"}, RuntimeCallbacks{})
	if err := runtime.Send(context.Background(), "second"); err != nil {
		t.Fatal(err)
	}
	if err := runtime.Send(context.Background(), "third"); err != nil {
		t.Fatal(err)
	}
	if err := runtime.FinishInput(); err != nil {
		t.Fatal(err)
	}
	for turn := 1; turn <= 2; turn++ {
		runtime.HandleLine(`{"type":"result","subtype":"success","session_id":"session-1","is_error":false,"result":"done"}`)
		if stdin.Closed() {
			t.Fatalf("stdin closed after result %d with later submitted turns pending", turn)
		}
		if runtime.Completed() {
			t.Fatalf("runtime completed after result %d with later submitted turns pending", turn)
		}
	}
	runtime.HandleLine(`{"type":"result","subtype":"success","session_id":"session-1","is_error":false,"result":"done"}`)
	if !stdin.Closed() || !runtime.Completed() {
		t.Fatalf("final result left stdin open=%t completed=%t", !stdin.Closed(), runtime.Completed())
	}
}

func TestRuntimeQueuesInputUntilInitializationAndSupportsFollowUp(t *testing.T) {
	t.Parallel()

	stdin := &runtimeWriter{}
	runtime := NewRuntime(stdin, RuntimeConfig{}, RuntimeCallbacks{})
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	if err := runtime.Send(context.Background(), "before ack"); err != nil {
		t.Fatal(err)
	}
	if len(runtimeLines(t, stdin.String())) != 1 {
		t.Fatalf("stdin = %q, want only initialize before ack", stdin.String())
	}
	ackRuntime(t, runtime, stdin)
	if err := runtime.Send(context.Background(), "follow up"); err != nil {
		t.Fatal(err)
	}
	lines := runtimeLines(t, stdin.String())
	if got := userContents(lines); !reflect.DeepEqual(got, []string{"", "before ack", "follow up"}) {
		t.Fatalf("user messages = %#v", got)
	}
}

func TestRuntimeRelaysPermissionUsingPrivateSuggestion(t *testing.T) {
	t.Parallel()

	stdin := &runtimeWriter{}
	var request providers.Interaction
	runtime := initializedRuntime(t, stdin, RuntimeConfig{Interactions: true}, RuntimeCallbacks{
		Interaction: func(value providers.Interaction) providers.InteractionHandle {
			request = value
			return noopInteractionHandle{}
		},
	})
	before := len(runtimeLines(t, stdin.String()))
	runtime.HandleLine(fixtureLine(t, "permission.jsonl", 0))
	if request.Kind != providers.InteractionKindPermission || request.Context.Tool != "Bash" || request.Context.Command != "curl -I https://example.invalid" {
		t.Fatalf("request = %#v", request)
	}
	if strings.Contains(request.Context.Detail, "tool-use-id") || strings.Contains(request.Message, "permission-request-id") {
		t.Fatalf("native IDs escaped through normalized request: %#v", request)
	}
	if got := decisionShape(request.Decisions); got != "allow/once,allow/persistent,deny/once" {
		t.Fatalf("decisions = %q", got)
	}
	if err := request.Respond(context.Background(), providers.InteractionResponse{Decision: 1}); err != nil {
		t.Fatal(err)
	}
	lines := runtimeLines(t, stdin.String())
	if len(lines) != before+1 {
		t.Fatalf("lines = %#v, want one control response", lines)
	}
	response := responsePayload(t, lines[len(lines)-1])
	want := map[string]any{
		"behavior":     "allow",
		"updatedInput": map[string]any{"command": "curl -I https://example.invalid", "description": "Fetch HTTP headers from example.invalid"},
		"updatedPermissions": []any{map[string]any{
			"type":     "addRules",
			"rules":    []any{map[string]any{"toolName": "Bash", "ruleContent": "curl -I https://example.invalid"}},
			"behavior": "allow", "destination": "localSettings",
		}},
	}
	if !reflect.DeepEqual(response, want) {
		t.Fatalf("response = %#v, want %#v", response, want)
	}
}

func TestRuntimePermissionPromptUsesApprovalCriticalContext(t *testing.T) {
	t.Parallel()

	stdin := &runtimeWriter{}
	var request providers.Interaction
	runtime := initializedRuntime(t, stdin, RuntimeConfig{Interactions: true}, RuntimeCallbacks{
		Interaction: captureClaudeInteraction(&request),
	})
	runtime.HandleLine(`{"type":"control_request","request_id":"private-request","request":{"subtype":"can_use_tool","tool_name":"Read","input":{"file_path":"../private/secret.txt"},"permission_suggestions":null,"blocked_path":"/private/secret.txt","tool_use_id":"private-tool-use","title":"Claude wants to read a file outside the workspace","display_name":"Read file","description":"Read a protected file","decision_reason":"The path is outside the workspace"}}`)
	if request.Title != "Read file" {
		t.Fatalf("title = %q, want compact display name", request.Title)
	}
	if request.Message != "Claude wants to read a file outside the workspace" {
		t.Fatalf("message = %q, want native permission title", request.Message)
	}
	if request.Context.Detail != "/private/secret.txt" || request.Context.Reason != "The path is outside the workspace" {
		t.Fatalf("context = %#v, want blocked path and reason", request.Context)
	}
}

func TestRuntimeRejectsMalformedPermissionContext(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		request string
	}{
		{name: "missing tool use ID", request: `{"subtype":"can_use_tool","tool_name":"Bash","input":{},"permission_suggestions":null,"blocked_path":null}`},
		{name: "empty tool use ID", request: `{"subtype":"can_use_tool","tool_name":"Bash","input":{},"permission_suggestions":null,"blocked_path":null,"tool_use_id":""}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			stdin := &runtimeWriter{}
			called := false
			runtime := initializedRuntime(t, stdin, RuntimeConfig{Interactions: true}, RuntimeCallbacks{
				Interaction: func(providers.Interaction) providers.InteractionHandle {
					called = true
					return noopInteractionHandle{}
				},
			})
			runtime.HandleLine(`{"type":"control_request","request_id":"private-request","request":` + test.request + `}`)
			if called {
				t.Fatal("malformed permission request was published")
			}
			lines := runtimeLines(t, stdin.String())
			response := objectField(t, lines[len(lines)-1], "response")
			if response["subtype"] != "error" {
				t.Fatalf("response = %#v, want control error", response)
			}
		})
	}
}

func TestRuntimePreservesEveryPermissionUpdateVariant(t *testing.T) {
	t.Parallel()

	stdin := &runtimeWriter{}
	var request providers.Interaction
	runtime := initializedRuntime(t, stdin, RuntimeConfig{Interactions: true}, RuntimeCallbacks{
		Interaction: captureClaudeInteraction(&request),
	})
	runtime.HandleLine(`{"type":"control_request","request_id":"permission-mode","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"pwd"},"permission_suggestions":[{"type":"setMode","mode":"bypassPermissions","destination":"projectSettings"},{"type":"addDirectories","directories":["/workspace"],"destination":"session"}],"blocked_path":null,"tool_use_id":"tool"}}`)
	if got := decisionShape(request.Decisions); got != "allow/once,allow/persistent,allow/conversation,deny/once" {
		t.Fatalf("decisions = %q", got)
	}
	modeDecision := request.Decisions[1]
	if !strings.Contains(modeDecision.Label, "bypassPermissions") || !strings.Contains(modeDecision.Description, "project settings") {
		t.Fatalf("mode decision hides persistent effect: %#v", modeDecision)
	}
	directoryDecision := request.Decisions[2]
	if !strings.Contains(strings.ToLower(directoryDecision.Label), "directory") || !strings.Contains(directoryDecision.Description, "current conversation") {
		t.Fatalf("directory decision hides update effect: %#v", directoryDecision)
	}
	if err := request.Respond(context.Background(), providers.InteractionResponse{Decision: 1}); err != nil {
		t.Fatal(err)
	}
	lines := runtimeLines(t, stdin.String())
	response := responsePayload(t, lines[len(lines)-1])
	wantPermissions := []any{map[string]any{
		"type": "setMode", "mode": "bypassPermissions", "destination": "projectSettings",
	}}
	if response["behavior"] != "allow" || !reflect.DeepEqual(response["updatedPermissions"], wantPermissions) {
		t.Fatalf("response = %#v, want exact permission update", response)
	}
}

func TestRuntimeRelaysAskUserQuestionFromFixture(t *testing.T) {
	t.Parallel()

	stdin := &runtimeWriter{}
	var request providers.Interaction
	runtime := initializedRuntime(t, stdin, RuntimeConfig{Interactions: true}, RuntimeCallbacks{
		Interaction: captureClaudeInteraction(&request),
	})
	runtime.HandleLine(fixtureLine(t, "question.jsonl", 0))
	if request.Kind != providers.InteractionKindQuestion || len(request.Questions) != 1 {
		t.Fatalf("request = %#v", request)
	}
	question := request.Questions[0]
	if question.Prompt != "Choose output format" || question.Kind != providers.InteractionQuestionSelect || len(question.Options) != 2 {
		t.Fatalf("question = %#v", question)
	}
	if err := request.Respond(context.Background(), providers.InteractionResponse{
		Answers: []providers.InteractionAnswer{{Question: 0, Options: []int{0}}},
	}); err != nil {
		t.Fatal(err)
	}
	lines := runtimeLines(t, stdin.String())
	want := decodeFixtureObject(t, fixtureLine(t, "question.jsonl", 1))
	if !reflect.DeepEqual(lines[len(lines)-1], want) {
		t.Fatalf("response = %#v, want captured %#v", lines[len(lines)-1], want)
	}
}

func TestRuntimeFailsClosedForAmbiguousQuestionDialogs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
	}{
		{
			name:  "duplicate question keys",
			input: `{"questions":[{"question":"Same?","header":"First","options":[{"label":"A","description":"First"},{"label":"B","description":"Second"}],"multiSelect":false},{"question":"Same?","header":"Second","options":[{"label":"C","description":"Third"},{"label":"D","description":"Fourth"}],"multiSelect":false}]}`,
		},
		{
			name:  "sanitized option collision",
			input: `{"questions":[{"question":"Choose","header":"Choice","options":[{"label":"A","description":"First"},{"label":"A\u202e","description":"Second"}],"multiSelect":false}]}`,
		},
		{
			name:  "unknown dialog field",
			input: `{"questions":[{"question":"Choose","header":"Choice","options":[{"label":"A","description":"First"},{"label":"B","description":"Second"}],"multiSelect":false,"futureKind":"free-text"}]}`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			stdin := &runtimeWriter{}
			called := false
			runtime := initializedRuntime(t, stdin, RuntimeConfig{Interactions: true}, RuntimeCallbacks{
				Interaction: func(providers.Interaction) providers.InteractionHandle {
					called = true
					return noopInteractionHandle{}
				},
			})
			runtime.HandleLine(`{"type":"control_request","request_id":"dialog","request":{"subtype":"can_use_tool","tool_name":"AskUserQuestion","display_name":"AskUserQuestion","input":` + test.input + `,"permission_suggestions":null,"blocked_path":null,"tool_use_id":"tool","requires_user_interaction":true}}`)
			if called {
				t.Fatal("ambiguous dialog was published")
			}
			lines := runtimeLines(t, stdin.String())
			response := responsePayload(t, lines[len(lines)-1])
			if response["behavior"] != "deny" {
				t.Fatalf("response = %#v, want fail-closed denial", response)
			}
		})
	}
}

func TestRuntimeRelaysMCPFormFromFixture(t *testing.T) {
	t.Parallel()

	stdin := &runtimeWriter{}
	var request providers.Interaction
	runtime := initializedRuntime(t, stdin, RuntimeConfig{Interactions: true}, RuntimeCallbacks{
		Interaction: captureClaudeInteraction(&request),
	})
	runtime.HandleLine(fixtureLine(t, "elicitation.jsonl", 0))
	if request.Kind != providers.InteractionKindForm || request.Title != "fixture" || len(request.Questions) != 1 {
		t.Fatalf("request = %#v", request)
	}
	if request.Questions[0].Prompt != "Nickname" || request.Questions[0].Kind != providers.InteractionQuestionText {
		t.Fatalf("question = %#v", request.Questions[0])
	}
	if err := request.Respond(context.Background(), providers.InteractionResponse{
		Answers: []providers.InteractionAnswer{{Question: 0, Values: []string{"Ada"}}},
	}); err != nil {
		t.Fatal(err)
	}
	lines := runtimeLines(t, stdin.String())
	want := decodeFixtureObject(t, fixtureLine(t, "elicitation.jsonl", 1))
	if !reflect.DeepEqual(lines[len(lines)-1], want) {
		t.Fatalf("response = %#v, want captured %#v", lines[len(lines)-1], want)
	}
}

func TestRuntimeCancelsMCPFormWithNativeCancelAction(t *testing.T) {
	t.Parallel()

	stdin := &runtimeWriter{}
	var request providers.Interaction
	runtime := initializedRuntime(t, stdin, RuntimeConfig{Interactions: true}, RuntimeCallbacks{
		Interaction: captureClaudeInteraction(&request),
	})
	runtime.HandleLine(fixtureLine(t, "elicitation.jsonl", 0))
	if err := request.Respond(context.Background(), providers.InteractionResponse{Cancel: true}); err != nil {
		t.Fatal(err)
	}
	lines := runtimeLines(t, stdin.String())
	response := responsePayload(t, lines[len(lines)-1])
	if response["action"] != "cancel" {
		t.Fatalf("response = %#v, want cancel action", response)
	}
}

func TestRuntimeDefaultDeclinesMCPFormWithoutPublishing(t *testing.T) {
	t.Parallel()

	stdin := &runtimeWriter{}
	called := false
	runtime := initializedRuntime(t, stdin, RuntimeConfig{}, RuntimeCallbacks{
		Interaction: func(providers.Interaction) providers.InteractionHandle {
			called = true
			return noopInteractionHandle{}
		},
	})
	runtime.HandleLine(fixtureLine(t, "elicitation.jsonl", 0))
	if called {
		t.Fatal("deny mode published an elicitation")
	}
	lines := runtimeLines(t, stdin.String())
	response := responsePayload(t, lines[len(lines)-1])
	if response["action"] != "decline" {
		t.Fatalf("response = %#v, want decline action", response)
	}
}

func TestRuntimeControlCancelSettlesPendingInteractionWithoutResponse(t *testing.T) {
	t.Parallel()

	stdin := &runtimeWriter{}
	handle := &recordingClaudeHandle{}
	runtime := initializedRuntime(t, stdin, RuntimeConfig{Interactions: true}, RuntimeCallbacks{
		Interaction: func(providers.Interaction) providers.InteractionHandle { return handle },
	})
	runtime.HandleLine(fixtureLine(t, "permission.jsonl", 0))
	before := stdin.String()
	runtime.HandleLine(fixtureLine(t, "cancel.jsonl", 0))
	if !handle.canceled() {
		t.Fatal("provider cancellation did not cancel public interaction")
	}
	if stdin.String() != before {
		t.Fatalf("cancel wrote a response: before %q after %q", before, stdin.String())
	}
}

func TestRuntimeDefaultDenyNeverPublishesOrWaits(t *testing.T) {
	t.Parallel()

	stdin := &runtimeWriter{}
	called := false
	runtime := initializedRuntime(t, stdin, RuntimeConfig{}, RuntimeCallbacks{
		Interaction: func(providers.Interaction) providers.InteractionHandle { called = true; return noopInteractionHandle{} },
	})
	runtime.HandleLine(fixtureLine(t, "permission.jsonl", 0))
	if called {
		t.Fatal("deny mode published an interaction")
	}
	lines := runtimeLines(t, stdin.String())
	response := responsePayload(t, lines[len(lines)-1])
	if response["behavior"] != "deny" {
		t.Fatalf("response = %#v, want deny", response)
	}
}

func TestRuntimeFailsClosedForUnknownControlSubtype(t *testing.T) {
	t.Parallel()

	stdin := &runtimeWriter{}
	runtime := initializedRuntime(t, stdin, RuntimeConfig{Interactions: true}, RuntimeCallbacks{})
	runtime.HandleLine(`{"type":"control_request","request_id":"private-unknown","request":{"subtype":"future_protocol"}}`)
	lines := runtimeLines(t, stdin.String())
	last := lines[len(lines)-1]
	response := objectField(t, last, "response")
	if response["subtype"] != "error" || response["request_id"] != "private-unknown" {
		t.Fatalf("response = %#v, want correlated error", last)
	}
}

func TestRuntimeRejectsMalformedTerminalResult(t *testing.T) {
	t.Parallel()

	stdin := &runtimeWriter{}
	var protocolErr error
	runtime := initializedRuntime(t, stdin, RuntimeConfig{}, RuntimeCallbacks{
		Error: func(err error) { protocolErr = err },
	})
	if err := runtime.FinishInput(); err != nil {
		t.Fatal(err)
	}
	runtime.HandleLine(`{"type":"result"}`)
	if protocolErr == nil || !strings.Contains(protocolErr.Error(), "result") {
		t.Fatalf("protocol error = %v, want malformed-result error", protocolErr)
	}
	if runtime.Completed() {
		t.Fatal("malformed result completed the runtime")
	}
}

func TestRuntimeRecordsErrorResultsAsTerminal(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		line string
	}{
		{
			name: "API failure uses success subtype",
			line: `{"type":"result","subtype":"success","session_id":"session-api-error","is_error":true,"error":"rate limited"}`,
		},
		{
			name: "execution failure uses error subtype",
			line: `{"type":"result","subtype":"error_during_execution","session_id":"session-execution-error","is_error":true,"result":"tool failed"}`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			stdin := &runtimeWriter{}
			var protocolErr error
			runtime := initializedRuntime(t, stdin, RuntimeConfig{}, RuntimeCallbacks{
				Error: func(err error) { protocolErr = err },
			})
			if err := runtime.FinishInput(); err != nil {
				t.Fatal(err)
			}
			runtime.HandleLine(test.line)
			if protocolErr == nil {
				t.Fatal("error result did not surface a protocol error")
			}
			if !runtime.Completed() {
				t.Fatal("error result was not recorded as terminal")
			}
			if !stdin.Closed() {
				t.Fatal("error result did not close finished input")
			}
		})
	}
}

func TestRuntimeMapsNativeActivityIDsAndSanitizesLabels(t *testing.T) {
	t.Parallel()

	stdin := &runtimeWriter{}
	var events []providers.StreamEvent
	runtime := initializedRuntime(t, stdin, RuntimeConfig{}, RuntimeCallbacks{
		Event: func(event providers.StreamEvent) { events = append(events, event) },
	})
	privateID := "private-tool-use-id"
	unsafeLabel := "safe\u202E" + strings.Repeat("x", 3_000)
	line, err := json.Marshal(map[string]any{
		"type": "assistant",
		"message": map[string]any{
			"role": "assistant",
			"content": []any{map[string]any{
				"type": "tool_use", "id": privateID, "name": "Bash",
				"input": map[string]any{"command": unsafeLabel},
			}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	runtime.HandleLine(string(line))
	if len(events) != 1 || len(events[0].Activities) != 1 {
		t.Fatalf("events = %#v, want one activity", events)
	}
	activity := events[0].Activities[0]
	if strings.Contains(activity.ID, privateID) || activity.ID == "" {
		t.Fatalf("activity ID = %q, want synthetic opaque ID", activity.ID)
	}
	if strings.ContainsRune(activity.Label, '\u202e') || len(activity.Label) > maxActivityDetailBytes {
		t.Fatalf("activity label was not display-sanitized: %q", activity.Label)
	}
}

func TestRuntimeConcurrentResponsesWriteExactlyOnce(t *testing.T) {
	t.Parallel()

	stdin := &runtimeWriter{}
	var request providers.Interaction
	runtime := initializedRuntime(t, stdin, RuntimeConfig{Interactions: true}, RuntimeCallbacks{
		Interaction: captureClaudeInteraction(&request),
	})
	runtime.HandleLine(fixtureLine(t, "permission.jsonl", 0))
	before := len(runtimeLines(t, stdin.String()))
	start := make(chan struct{})
	errs := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			errs <- request.Respond(context.Background(), providers.InteractionResponse{Decision: 0})
		}()
	}
	close(start)
	first, second := <-errs, <-errs
	if !((first == nil && errors.Is(second, providers.ErrInteractionClosed)) || (second == nil && errors.Is(first, providers.ErrInteractionClosed))) {
		t.Fatalf("response errors = %v, %v", first, second)
	}
	if got := len(runtimeLines(t, stdin.String())); got != before+1 {
		t.Fatalf("line count = %d, want %d", got, before+1)
	}
}

func TestRuntimeFailsClosedForDuplicateRequestIDDuringResponse(t *testing.T) {
	t.Parallel()

	stdin := newCloseUnblocksWriter(2)
	var requestsMu sync.Mutex
	var requests []providers.Interaction
	var protocolErr error
	runtime := NewRuntime(stdin, RuntimeConfig{Interactions: true}, RuntimeCallbacks{
		Interaction: func(request providers.Interaction) providers.InteractionHandle {
			requestsMu.Lock()
			requests = append(requests, request)
			requestsMu.Unlock()
			return noopInteractionHandle{}
		},
		Error: func(err error) { protocolErr = err },
	})
	defer runtime.Close()
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	lines := runtimeLines(t, stdin.String())
	initializeID := stringField(t, lines[0], "request_id")
	ack := strings.Replace(fixtureLine(t, "initialize.jsonl", 1), "fixture-init", initializeID, 1)
	runtime.HandleLine(ack)
	runtime.HandleLine(fixtureLine(t, "permission.jsonl", 0))
	requestsMu.Lock()
	first := requests[0]
	requestsMu.Unlock()
	respondDone := make(chan error, 1)
	go func() {
		respondDone <- first.Respond(context.Background(), providers.InteractionResponse{Decision: 0})
	}()
	select {
	case <-stdin.blocked:
	case <-time.After(time.Second):
		t.Fatal("first response did not block in the writer")
	}

	runtime.HandleLine(fixtureLine(t, "permission.jsonl", 0))
	requestsMu.Lock()
	requestCount := len(requests)
	requestsMu.Unlock()
	if requestCount != 1 {
		t.Fatalf("published requests = %d, want one", requestCount)
	}
	if protocolErr == nil || !strings.Contains(protocolErr.Error(), "duplicate") {
		t.Fatalf("protocol error = %v, want duplicate request error", protocolErr)
	}
	select {
	case err := <-respondDone:
		if err == nil {
			t.Fatal("blocked response succeeded after duplicate request")
		}
	case <-time.After(time.Second):
		t.Fatal("duplicate request did not close the blocked transport")
	}
}

func TestRuntimeInteractionWriteFailureClosesTransport(t *testing.T) {
	t.Parallel()

	wantErr := errors.New("write failed")
	stdin := &runtimeWriter{failAfter: 2, writeErr: wantErr}
	var request providers.Interaction
	var protocolErr error
	runtime := initializedRuntime(t, stdin, RuntimeConfig{Interactions: true}, RuntimeCallbacks{
		Interaction: captureClaudeInteraction(&request),
		Error:       func(err error) { protocolErr = err },
	})
	runtime.HandleLine(fixtureLine(t, "permission.jsonl", 0))
	err := request.Respond(context.Background(), providers.InteractionResponse{Decision: 0})
	if !errors.Is(err, wantErr) {
		t.Fatalf("Respond error = %v, want %v", err, wantErr)
	}
	if !stdin.Closed() {
		t.Fatal("Claude stdin remained open after an interaction write failure")
	}
	if !errors.Is(protocolErr, wantErr) {
		t.Fatalf("protocol error = %v, want %v", protocolErr, wantErr)
	}
	if strings.Contains(protocolErr.Error(), "permission-request-id") || strings.Contains(protocolErr.Error(), "curl -I") {
		t.Fatalf("protocol error leaked native request data: %v", protocolErr)
	}
}

func TestRuntimeCloseUnblocksInteractionWrite(t *testing.T) {
	t.Parallel()

	stdin := newCloseUnblocksWriter(2)
	var request providers.Interaction
	handle := &recordingClaudeHandle{}
	var protocolErr error
	runtime := NewRuntime(stdin, RuntimeConfig{Interactions: true}, RuntimeCallbacks{
		Interaction: func(interaction providers.Interaction) providers.InteractionHandle {
			request = interaction
			return handle
		},
		Error: func(err error) { protocolErr = err },
	})
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	lines := runtimeLines(t, stdin.String())
	initializeID := stringField(t, lines[0], "request_id")
	ack := strings.Replace(fixtureLine(t, "initialize.jsonl", 1), "fixture-init", initializeID, 1)
	runtime.HandleLine(ack)
	runtime.HandleLine(fixtureLine(t, "permission.jsonl", 0))

	respondDone := make(chan error, 1)
	go func() {
		respondDone <- request.Respond(context.Background(), providers.InteractionResponse{Decision: 0})
	}()
	select {
	case <-stdin.blocked:
	case <-time.After(time.Second):
		t.Fatal("interaction write did not block")
	}
	closeDone := make(chan error, 1)
	go func() { closeDone <- runtime.Close() }()
	select {
	case err := <-closeDone:
		if err != nil {
			t.Fatalf("Close error = %v", err)
		}
	case <-time.After(100 * time.Millisecond):
		_ = stdin.Close()
		<-closeDone
		t.Fatal("Runtime.Close waited behind a blocked stdin write")
	}
	if err := <-respondDone; !errors.Is(err, providers.ErrInteractionClosed) {
		t.Fatalf("Respond error = %v, want ErrInteractionClosed", err)
	}
	if !handle.canceled() {
		t.Fatal("Close did not cancel the claimed interaction")
	}
	if protocolErr != nil {
		t.Fatalf("Close-induced response failure reported protocol error: %v", protocolErr)
	}
}

func TestRuntimeClosePreventsRequestsRegisteringAfterDetach(t *testing.T) {
	t.Parallel()

	stdin := &runtimeWriter{}
	cancelStarted := make(chan struct{})
	releaseCancel := make(chan struct{})
	secondPublished := make(chan struct{})
	first := true
	runtime := initializedRuntime(t, stdin, RuntimeConfig{Interactions: true}, RuntimeCallbacks{
		Interaction: func(providers.Interaction) providers.InteractionHandle {
			if first {
				first = false
				return blockingClaudeCancelHandle{started: cancelStarted, release: releaseCancel}
			}
			close(secondPublished)
			return noopInteractionHandle{}
		},
	})
	runtime.HandleLine(fixtureLine(t, "permission.jsonl", 0))
	closeDone := make(chan error, 1)
	go func() { closeDone <- runtime.Close() }()
	select {
	case <-cancelStarted:
	case <-time.After(time.Second):
		t.Fatal("Close did not begin canceling the detached request")
	}
	second := strings.Replace(fixtureLine(t, "permission.jsonl", 0), "permission-request-id", "second-request-id", 1)
	runtime.HandleLine(second)
	select {
	case <-secondPublished:
		t.Fatal("request registered after Close detached the request map")
	default:
	}
	close(releaseCancel)
	if err := <-closeDone; err != nil {
		t.Fatal(err)
	}
}

func TestRuntimeContextCancellationUnblocksInteractionWrite(t *testing.T) {
	t.Parallel()

	stdin := newCloseUnblocksWriter(2)
	var request providers.Interaction
	var protocolErr error
	runtime := NewRuntime(stdin, RuntimeConfig{Interactions: true}, RuntimeCallbacks{
		Interaction: captureClaudeInteraction(&request),
		Error:       func(err error) { protocolErr = err },
	})
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	lines := runtimeLines(t, stdin.String())
	initializeID := stringField(t, lines[0], "request_id")
	ack := strings.Replace(fixtureLine(t, "initialize.jsonl", 1), "fixture-init", initializeID, 1)
	runtime.HandleLine(ack)
	runtime.HandleLine(fixtureLine(t, "permission.jsonl", 0))

	ctx, cancel := context.WithCancel(context.Background())
	respondDone := make(chan error, 1)
	go func() {
		respondDone <- request.Respond(ctx, providers.InteractionResponse{Decision: 0})
	}()
	select {
	case <-stdin.blocked:
	case <-time.After(time.Second):
		t.Fatal("interaction write did not block")
	}
	cancel()
	select {
	case err := <-respondDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Respond error = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("context cancellation did not unblock interaction write")
	}
	if !stdin.Closed() {
		t.Fatal("Claude stdin remained open after canceled interaction write")
	}
	if protocolErr != nil {
		t.Fatalf("context cancellation reported protocol error: %v", protocolErr)
	}
}

func initializedRuntime(t *testing.T, stdin *runtimeWriter, config RuntimeConfig, callbacks RuntimeCallbacks) *Runtime {
	t.Helper()
	runtime := NewRuntime(stdin, config, callbacks)
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	ackRuntime(t, runtime, stdin)
	return runtime
}

func ackRuntime(t *testing.T, runtime *Runtime, stdin *runtimeWriter) {
	t.Helper()
	lines := runtimeLines(t, stdin.String())
	requestID := stringField(t, lines[0], "request_id")
	ack := strings.Replace(fixtureLine(t, "initialize.jsonl", 1), "fixture-init", requestID, 1)
	runtime.HandleLine(ack)
}

func fixtureLine(t *testing.T, name string, index int) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if index < 0 || index >= len(lines) {
		t.Fatalf("fixture %s has %d lines, requested %d", name, len(lines), index)
	}
	return lines[index]
}

func runtimeLines(t *testing.T, data string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(data), "\n") {
		if line == "" {
			continue
		}
		lines = append(lines, decodeFixtureObject(t, line))
	}
	return lines
}

func decodeFixtureObject(t *testing.T, line string) map[string]any {
	t.Helper()
	var value map[string]any
	if err := json.Unmarshal([]byte(line), &value); err != nil {
		t.Fatalf("decode %q: %v", line, err)
	}
	return value
}

func stringField(t *testing.T, object map[string]any, key string) string {
	t.Helper()
	value, ok := object[key].(string)
	if !ok || value == "" {
		t.Fatalf("%s = %#v, want string", key, object[key])
	}
	return value
}

func objectField(t *testing.T, object map[string]any, key string) map[string]any {
	t.Helper()
	value, ok := object[key].(map[string]any)
	if !ok {
		t.Fatalf("%s = %#v, want object", key, object[key])
	}
	return value
}

func responsePayload(t *testing.T, line map[string]any) map[string]any {
	t.Helper()
	wrapper := objectField(t, line, "response")
	return objectField(t, wrapper, "response")
}

func userContents(lines []map[string]any) []string {
	var contents []string
	for _, line := range lines {
		if line["type"] != "user" {
			continue
		}
		message, _ := line["message"].(map[string]any)
		content, _ := message["content"].(string)
		contents = append(contents, content)
	}
	return contents
}

func decisionShape(decisions []providers.InteractionDecision) string {
	parts := make([]string, 0, len(decisions))
	for _, decision := range decisions {
		parts = append(parts, string(decision.Effect)+"/"+string(decision.Scope))
	}
	return strings.Join(parts, ",")
}

func captureClaudeInteraction(target *providers.Interaction) func(providers.Interaction) providers.InteractionHandle {
	return func(request providers.Interaction) providers.InteractionHandle {
		*target = request
		return noopInteractionHandle{}
	}
}

type runtimeWriter struct {
	mu        sync.Mutex
	buffer    bytes.Buffer
	closed    bool
	writes    int
	failAfter int
	writeErr  error
	closeErr  error
}

func (w *runtimeWriter) Write(data []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return 0, os.ErrClosed
	}
	if w.failAfter > 0 && w.writes >= w.failAfter {
		return 0, w.writeErr
	}
	w.writes++
	return w.buffer.Write(data)
}

func (w *runtimeWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	return w.closeErr
}

func (w *runtimeWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buffer.String()
}

func (w *runtimeWriter) Closed() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.closed
}

type noopInteractionHandle struct{}

func (noopInteractionHandle) Resolve()   {}
func (noopInteractionHandle) Cancel()    {}
func (noopInteractionHandle) Fail(error) {}

type blockingClaudeCancelHandle struct {
	started chan struct{}
	release chan struct{}
}

func (blockingClaudeCancelHandle) Resolve() {}
func (h blockingClaudeCancelHandle) Cancel() {
	close(h.started)
	<-h.release
}
func (blockingClaudeCancelHandle) Fail(error) {}

type recordingClaudeHandle struct {
	mu        sync.Mutex
	wasCancel bool
}

func (*recordingClaudeHandle) Resolve() {}
func (h *recordingClaudeHandle) Cancel() {
	h.mu.Lock()
	h.wasCancel = true
	h.mu.Unlock()
}
func (*recordingClaudeHandle) Fail(error) {}
func (h *recordingClaudeHandle) canceled() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.wasCancel
}

type closeUnblocksWriter struct {
	mu        sync.Mutex
	buffer    bytes.Buffer
	writes    int
	blockAt   int
	blocked   chan struct{}
	unblock   chan struct{}
	blockOnce sync.Once
	closeOnce sync.Once
}

func newCloseUnblocksWriter(blockAt int) *closeUnblocksWriter {
	return &closeUnblocksWriter{
		blockAt: blockAt, blocked: make(chan struct{}), unblock: make(chan struct{}),
	}
}

func (w *closeUnblocksWriter) Write(data []byte) (int, error) {
	w.mu.Lock()
	if w.writes < w.blockAt {
		w.writes++
		n, err := w.buffer.Write(data)
		w.mu.Unlock()
		return n, err
	}
	w.mu.Unlock()
	w.blockOnce.Do(func() { close(w.blocked) })
	<-w.unblock
	return 0, os.ErrClosed
}

func (w *closeUnblocksWriter) Close() error {
	w.closeOnce.Do(func() { close(w.unblock) })
	return nil
}

func (w *closeUnblocksWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buffer.String()
}

func (w *closeUnblocksWriter) Closed() bool {
	select {
	case <-w.unblock:
		return true
	default:
		return false
	}
}
