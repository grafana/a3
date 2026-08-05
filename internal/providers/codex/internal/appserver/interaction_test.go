package codexapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/grafana/a3/internal/providers"
)

func TestRuntimeRelayUsesAskCapableApprovalPolicy(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	runtime := New(&stdin, Config{Interactions: true}, Callbacks{})
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	runtime.HandleLine(`{"id":1,"result":{}}`)
	lines := rpcLines(t, stdin.String())
	assertRPC(t, lines[2], "thread/start", map[string]any{"approvalPolicy": "on-request"})
}

func TestRuntimeRelaysCommandApprovalWithStringID(t *testing.T) {
	t.Parallel()

	runtime, stdin, request, _ := captureInteraction(t, `"approval-1"`, commandApprovalRPC,
		`{"threadId":"thread-1","turnId":"turn-1","itemId":"command-1","startedAtMs":1,"command":"go test ./...","cwd":"/workspace","reason":"Run tests","availableDecisions":["accept","decline"]}`)
	if runtime.Completed() {
		t.Fatal("runtime completed while command approval was pending")
	}
	if request.Context.Command != "go test ./..." || request.Context.Workdir != "/workspace" || request.Context.Reason != "Run tests" {
		t.Fatalf("context = %#v", request.Context)
	}
	if err := request.Respond(context.Background(), providers.InteractionResponse{Decision: 0}); err != nil {
		t.Fatal(err)
	}
	assertRPCResult(t, stdin.String(), "approval-1", map[string]any{"decision": "accept"})
}

func TestRuntimeFailsClosedWhenCommandOffersNoDecisions(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	called := false
	runtime := New(&stdin, Config{Interactions: true}, Callbacks{Interaction: func(providers.Interaction) providers.InteractionHandle {
		called = true
		return &recordingInteractionHandle{}
	}})
	runtime.HandleLine(`{"id":11,"method":"item/commandExecution/requestApproval","params":{"threadId":"t","turnId":"u","itemId":"i","startedAtMs":1,"availableDecisions":[]}}`)
	if called {
		t.Fatal("approval without offered decisions was relayed")
	}
	assertRPCResult(t, stdin.String(), float64(11), map[string]any{"decision": "decline"})
}

func TestRuntimeSummarizesAdditionalCommandPrivileges(t *testing.T) {
	t.Parallel()

	_, _, request, _ := captureInteraction(t, `"network-approval"`, commandApprovalRPC,
		`{"threadId":"t","turnId":"u","itemId":"i","startedAtMs":1,"command":"curl https://api.example.test","cwd":"/workspace","additionalPermissions":{"fileSystem":{"read":["/private/token-cache"]},"network":{"enabled":true}},"networkApprovalContext":{"host":"api.example.test","protocol":"https"},"proposedExecpolicyAmendment":["sensitive","native","tokens"],"availableDecisions":["accept","decline"]}`)
	if !strings.Contains(request.Context.Detail, "filesystem and network access") || !strings.Contains(request.Context.Detail, "api.example.test") {
		t.Fatalf("detail = %q, want display-safe privilege summary", request.Context.Detail)
	}
	if strings.Contains(request.Context.Detail, "/private/token-cache") || strings.Contains(request.Context.Detail, "sensitive") {
		t.Fatalf("detail leaked private approval payload: %q", request.Context.Detail)
	}
}

func TestRuntimeClassifiesPersistentNetworkDenial(t *testing.T) {
	t.Parallel()

	_, _, request, _ := captureInteraction(t, `"network-denial"`, commandApprovalRPC,
		`{"threadId":"t","turnId":"u","itemId":"i","startedAtMs":1,"availableDecisions":[{"applyNetworkPolicyAmendment":{"network_policy_amendment":{"host":"api.example.test","action":"deny"}}}]}`)
	if len(request.Decisions) != 1 {
		t.Fatalf("decisions = %#v, want one", request.Decisions)
	}
	decision := request.Decisions[0]
	if decision.Effect != providers.InteractionDecisionDeny || decision.Scope != providers.InteractionScopePersistent {
		t.Fatalf("decision = %#v, want persistent denial", decision)
	}
}

func TestRuntimeRelaysFileChangeApproval(t *testing.T) {
	t.Parallel()

	_, stdin, request, _ := captureInteraction(t, `12`, fileChangeApprovalRPC,
		`{"threadId":"thread-1","turnId":"turn-1","itemId":"patch-1","startedAtMs":1,"reason":"Update generated files","grantRoot":"/workspace/generated"}`)
	if request.Kind != providers.InteractionKindPermission || request.Context.Tool != "file-change" || request.Context.Detail != "/workspace/generated" {
		t.Fatalf("request = %#v", request)
	}
	if got := decisionSummary(request.Decisions); got != "allow/once,allow/conversation,deny/once" {
		t.Fatalf("decisions = %q", got)
	}
	if err := request.Respond(context.Background(), providers.InteractionResponse{Decision: 1}); err != nil {
		t.Fatal(err)
	}
	assertRPCResult(t, stdin.String(), float64(12), map[string]any{"decision": "acceptForSession"})
}

func TestRuntimeRelaysPermissionProfileWithoutPublishingNativePayload(t *testing.T) {
	t.Parallel()

	_, stdin, request, _ := captureInteraction(t, `13`, permissionsApprovalRPC,
		`{"threadId":"thread-1","turnId":"turn-1","itemId":"permission-1","startedAtMs":1,"cwd":"/workspace","reason":"Needs dependency cache","permissions":{"fileSystem":{"read":["/private/cache"],"write":["/private/output"]},"network":{"enabled":true}}}`)
	if request.Context.Workdir != "/workspace" || request.Context.Reason != "Needs dependency cache" {
		t.Fatalf("context = %#v", request.Context)
	}
	if strings.Contains(request.Context.Detail, "/private/") {
		t.Fatalf("display detail leaked native permission paths: %q", request.Context.Detail)
	}
	if err := request.Respond(context.Background(), providers.InteractionResponse{Decision: 1}); err != nil {
		t.Fatal(err)
	}
	assertRPCResult(t, stdin.String(), float64(13), map[string]any{
		"permissions": map[string]any{
			"fileSystem": map[string]any{"read": []any{"/private/cache"}, "write": []any{"/private/output"}},
			"network":    map[string]any{"enabled": true},
		},
		"scope": "session",
	})
}

func TestRuntimeRejectsMalformedPermissionProfile(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	runtime := New(&stdin, Config{Interactions: true}, Callbacks{})
	runtime.HandleLine(`{"id":131,"method":"item/permissions/requestApproval","params":{"threadId":"t","turnId":"u","itemId":"i","startedAtMs":1,"cwd":"/workspace","permissions":{"unlimitedHostAccess":true}}}`)
	lines := rpcLines(t, stdin.String())
	errObject, _ := lines[0]["error"].(map[string]any)
	if errObject["code"] != float64(rpcInvalidParams) || runtime.Completed() {
		t.Fatalf("response = %#v, completed = %v", lines[0], runtime.Completed())
	}
}

func TestRuntimeRelaysToolUserInputWithPrivateQuestionIDs(t *testing.T) {
	t.Parallel()

	started := time.Now()
	_, stdin, request, _ := captureInteraction(t, `14`, toolUserInputRPC,
		`{"threadId":"thread-1","turnId":"turn-1","itemId":"input-1","autoResolutionMs":5000,"questions":[{"id":"private-environment","header":"Environment","question":"Where should this deploy?","options":[{"label":"Staging","description":"Shared test environment"},{"label":"Production","description":"Customer environment"}]},{"id":"private-token","header":"Token","question":"Deployment token","isSecret":true}]}`)
	if request.Kind != providers.InteractionKindQuestion || len(request.Questions) != 2 {
		t.Fatalf("request = %#v", request)
	}
	if request.Questions[0].Kind != providers.InteractionQuestionSelect || request.Questions[1].Kind != providers.InteractionQuestionSecret {
		t.Fatalf("questions = %#v", request.Questions)
	}
	if request.Questions[0].Prompt == "private-environment" || request.Questions[1].Prompt == "private-token" {
		t.Fatalf("private question IDs leaked: %#v", request.Questions)
	}
	if request.Deadline.Before(started.Add(4*time.Second)) || request.Deadline.After(started.Add(6*time.Second)) {
		t.Fatalf("deadline = %v, want about five seconds", request.Deadline)
	}
	if err := request.Respond(context.Background(), providers.InteractionResponse{Answers: []providers.InteractionAnswer{
		{Question: 0, Options: []int{1}},
		{Question: 1, Values: []string{"super-secret"}},
	}}); err != nil {
		t.Fatal(err)
	}
	assertRPCResult(t, stdin.String(), float64(14), map[string]any{"answers": map[string]any{
		"private-environment": map[string]any{"answers": []any{"Production"}},
		"private-token":       map[string]any{"answers": []any{"super-secret"}},
	}})
}

func TestRuntimeFailsClosedForUnsupportedOtherInput(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	called := false
	runtime := New(&stdin, Config{Interactions: true}, Callbacks{Interaction: func(providers.Interaction) providers.InteractionHandle {
		called = true
		return &recordingInteractionHandle{}
	}})
	runtime.HandleLine(`{"id":141,"method":"item/tool/requestUserInput","params":{"threadId":"t","turnId":"u","itemId":"i","questions":[{"id":"q","header":"Target","question":"Where?","isOther":true,"options":[{"label":"Known","description":"Known target"}]}]}}`)
	if called {
		t.Fatal("unsupported free-form option was relayed")
	}
	assertRPCResult(t, stdin.String(), float64(141), map[string]any{"answers": map[string]any{}})
}

func TestRuntimeRelaysMCPFormUsingTypedContent(t *testing.T) {
	t.Parallel()

	_, stdin, request, _ := captureInteraction(t, `15`, mcpElicitationRPC,
		`{"threadId":"thread-1","turnId":"turn-1","serverName":"deployments","mode":"form","message":"Configure deployment","requestedSchema":{"type":"object","required":["environment","approved"],"properties":{"approved":{"type":"boolean","title":"Approve"},"count":{"type":"integer","title":"Replica count"},"environment":{"type":"string","title":"Environment","oneOf":[{"const":"staging","title":"Staging"},{"const":"production","title":"Production"}]},"tags":{"type":"array","title":"Tags","items":{"type":"string","enum":["blue","green"]}}}}}`)
	if request.Kind != providers.InteractionKindForm || request.Title != "deployments" || request.Message != "Configure deployment" {
		t.Fatalf("request = %#v", request)
	}
	if got := questionKinds(request.Questions); got != "confirm,text,select,multi-select" {
		t.Fatalf("question kinds = %q", got)
	}
	if err := request.Respond(context.Background(), providers.InteractionResponse{Answers: []providers.InteractionAnswer{
		{Question: 0, Values: []string{"true"}},
		{Question: 1, Values: []string{"3"}},
		{Question: 2, Options: []int{1}},
		{Question: 3, Options: []int{0, 1}},
	}}); err != nil {
		t.Fatal(err)
	}
	assertRPCResult(t, stdin.String(), float64(15), map[string]any{
		"action": "accept",
		"content": map[string]any{
			"approved": true, "count": float64(3), "environment": "production", "tags": []any{"blue", "green"},
		},
	})
}

func TestRuntimeAcceptsTitledMCPMultiSelectSchema(t *testing.T) {
	t.Parallel()

	_, _, request, _ := captureInteraction(t, `150`, mcpElicitationRPC,
		`{"threadId":"t","serverName":"deployments","mode":"form","message":"Configure","requestedSchema":{"type":"object","properties":{"tags":{"type":"array","items":{"anyOf":[{"const":"blue","title":"Blue"},{"const":"green","title":"Green"}]}}}}}`)
	if len(request.Questions) != 1 || request.Questions[0].Kind != providers.InteractionQuestionMultiSelect {
		t.Fatalf("questions = %#v, want titled multi-select", request.Questions)
	}
	if got := request.Questions[0].Options; len(got) != 2 || got[0].Label != "Blue" || got[1].Label != "Green" {
		t.Fatalf("options = %#v", got)
	}
}

func TestRuntimeValidatesMCPFormBeforeProviderWrite(t *testing.T) {
	t.Parallel()

	_, stdin, request, _ := captureInteraction(t, `151`, mcpElicitationRPC,
		`{"threadId":"t","serverName":"deployments","mode":"form","message":"Configure","requestedSchema":{"type":"object","required":["count"],"properties":{"count":{"type":"integer","minimum":1,"maximum":5}}}}`)
	response := providers.InteractionResponse{Answers: []providers.InteractionAnswer{{Question: 0, Values: []string{"many"}}}}
	if request.Validate == nil || request.Validate(response) == nil {
		t.Fatal("invalid integer response passed pre-claim validation")
	}
	if stdin.Len() != 0 {
		t.Fatalf("stdin after validation = %q", stdin.String())
	}
}

func TestRuntimeRelaysMCPURLElicitation(t *testing.T) {
	t.Parallel()

	_, stdin, request, _ := captureInteraction(t, `16`, mcpElicitationRPC,
		`{"threadId":"thread-1","serverName":"accounts","mode":"url","message":"Sign in","elicitationId":"login-1","url":"https://example.test/login"}`)
	if request.Kind != providers.InteractionKindPermission || request.Context.Detail != "https://example.test/login" {
		t.Fatalf("request = %#v", request)
	}
	if err := request.Respond(context.Background(), providers.InteractionResponse{Decision: 0}); err != nil {
		t.Fatal(err)
	}
	assertRPCResult(t, stdin.String(), float64(16), map[string]any{"action": "accept"})
}

func TestRuntimeFailsClosedForOpenAIFormElicitation(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	called := false
	runtime := New(&stdin, Config{Interactions: true}, Callbacks{Interaction: func(providers.Interaction) providers.InteractionHandle {
		called = true
		return &recordingInteractionHandle{}
	}})
	runtime.HandleLine(`{"id":17,"method":"mcpServer/elicitation/request","params":{"threadId":"thread-1","serverName":"accounts","mode":"openai/form","message":"Sign in","requestedSchema":{"opaque":true}}}`)
	if called {
		t.Fatal("unsupported OpenAI form was relayed")
	}
	assertRPCResult(t, stdin.String(), float64(17), map[string]any{"action": "decline"})
}

func TestRuntimeReturnsRPCErrorWithoutFailingTurn(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		line   string
		code   float64
		method string
	}{
		{name: "malformed supported request", line: `{"id":21,"method":"item/fileChange/requestApproval","params":{}}`, code: rpcInvalidParams},
		{name: "malformed structured decision", line: `{"id":22,"method":"item/commandExecution/requestApproval","params":{"threadId":"t","turnId":"u","itemId":"i","startedAtMs":1,"availableDecisions":[{"acceptWithExecpolicyAmendment":{}}]}}`, code: rpcInvalidParams},
		{name: "command action missing required fields", line: `{"id":23,"method":"item/commandExecution/requestApproval","params":{"threadId":"t","turnId":"u","itemId":"i","startedAtMs":1,"commandActions":[{"type":"read"}],"availableDecisions":["decline"]}}`, code: rpcInvalidParams},
		{name: "MCP property has forbidden constraint", line: `{"id":24,"method":"mcpServer/elicitation/request","params":{"threadId":"t","serverName":"mcp","mode":"form","message":"Configure","requestedSchema":{"type":"object","properties":{"count":{"type":"number","minLength":1}}}}}`, code: rpcInvalidParams},
		{name: "MCP property has inverted bounds", line: `{"id":25,"method":"mcpServer/elicitation/request","params":{"threadId":"t","serverName":"mcp","mode":"form","message":"Configure","requestedSchema":{"type":"object","properties":{"name":{"type":"string","minLength":5,"maxLength":2}}}}}`, code: rpcInvalidParams},
		{name: "unknown request", line: `{"id":"request-23","method":"future/request","params":{}}`, code: rpcMethodNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdin bytes.Buffer
			var gotErr error
			runtime := New(&stdin, Config{Interactions: true}, Callbacks{Error: func(err error) { gotErr = err }})
			runtime.HandleLine(tt.line)
			if runtime.Completed() || gotErr != nil {
				t.Fatalf("completed = %v, error = %v", runtime.Completed(), gotErr)
			}
			lines := rpcLines(t, stdin.String())
			if len(lines) != 1 {
				t.Fatalf("responses = %#v", lines)
			}
			errObject, _ := lines[0]["error"].(map[string]any)
			if errObject["code"] != tt.code {
				t.Fatalf("error = %#v, want code %v", errObject, tt.code)
			}
		})
	}
}

func TestRuntimeDenyModeUsesSafeNativeResponses(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		method string
		params string
		want   map[string]any
	}{
		{name: "command", method: commandApprovalRPC, params: `{"threadId":"t","turnId":"u","itemId":"i","startedAtMs":1}`, want: map[string]any{"decision": "decline"}},
		{name: "file change", method: fileChangeApprovalRPC, params: `{"threadId":"t","turnId":"u","itemId":"i","startedAtMs":1}`, want: map[string]any{"decision": "decline"}},
		{name: "permissions", method: permissionsApprovalRPC, params: `{"threadId":"t","turnId":"u","itemId":"i","startedAtMs":1,"cwd":"/workspace","permissions":{"network":{"enabled":true}}}`, want: map[string]any{"permissions": map[string]any{}, "scope": "turn"}},
		{name: "user input", method: toolUserInputRPC, params: `{"threadId":"t","turnId":"u","itemId":"i","questions":[{"id":"q","header":"Question","question":"Continue?"}]}`, want: map[string]any{"answers": map[string]any{}}},
		{name: "elicitation", method: mcpElicitationRPC, params: `{"threadId":"t","serverName":"mcp","mode":"url","message":"Sign in","elicitationId":"e","url":"https://example.test"}`, want: map[string]any{"action": "decline"}},
	}
	for index, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdin bytes.Buffer
			called := false
			runtime := New(&stdin, Config{}, Callbacks{Interaction: func(providers.Interaction) providers.InteractionHandle {
				called = true
				return &recordingInteractionHandle{}
			}})
			line, err := json.Marshal(map[string]any{
				"id": index + 30, "method": tt.method, "params": json.RawMessage(tt.params),
			})
			if err != nil {
				t.Fatal(err)
			}
			runtime.HandleLine(string(line))
			if called {
				t.Fatal("deny mode invoked interaction callback")
			}
			assertRPCResult(t, stdin.String(), float64(index+30), tt.want)
		})
	}
}

func TestRuntimeConsumesServerRequestResolvedOnce(t *testing.T) {
	t.Parallel()

	runtime, _, _, handle := captureInteraction(t, `"approval-9"`, fileChangeApprovalRPC,
		`{"threadId":"thread-1","turnId":"turn-1","itemId":"patch-1","startedAtMs":1}`)
	runtime.HandleLine(`{"method":"serverRequest/resolved","params":{"threadId":"thread-1","requestId":"approval-9"}}`)
	runtime.HandleLine(`{"method":"serverRequest/resolved","params":{"threadId":"thread-1","requestId":"approval-9"}}`)
	if got := handle.resolved.Load(); got != 1 {
		t.Fatalf("resolve calls = %d, want one", got)
	}
}

func TestRuntimeResponseClaimWinsConcurrentNativeResolution(t *testing.T) {
	t.Parallel()

	stdin := &blockingServerResponseWriter{started: make(chan struct{}), release: make(chan struct{})}
	var request providers.Interaction
	handle := &recordingInteractionHandle{}
	runtime := New(stdin, Config{Interactions: true}, Callbacks{Interaction: func(value providers.Interaction) providers.InteractionHandle {
		request = value
		return handle
	}})
	runtime.HandleLine(`{"id":"race-1","method":"item/fileChange/requestApproval","params":{"threadId":"t","turnId":"u","itemId":"i","startedAtMs":1}}`)
	done := make(chan error, 1)
	go func() {
		done <- request.Respond(context.Background(), providers.InteractionResponse{Decision: 0})
	}()
	<-stdin.started
	runtime.HandleLine(`{"method":"serverRequest/resolved","params":{"threadId":"t","requestId":"race-1"}}`)
	resolvedBeforeWrite := handle.resolved.Load()
	close(stdin.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if resolvedBeforeWrite != 0 {
		t.Fatalf("native resolution terminalized claimed response %d time(s)", resolvedBeforeWrite)
	}
}

func TestRuntimeStopBeforeHandleAttachmentSettlesBeforeLostResponseReturns(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	published := make(chan providers.Interaction, 1)
	release := make(chan struct{})
	handle := &recordingInteractionHandle{}
	runtime := New(&stdin, Config{Interactions: true}, Callbacks{Interaction: func(request providers.Interaction) providers.InteractionHandle {
		published <- request
		<-release
		return handle
	}})
	handled := make(chan struct{})
	go func() {
		runtime.HandleLine(`{"id":"stop-race","method":"item/fileChange/requestApproval","params":{"threadId":"t","turnId":"u","itemId":"i","startedAtMs":1}}`)
		close(handled)
	}()
	request := <-published
	if err := runtime.Stop(); err != nil {
		t.Fatal(err)
	}
	responded := make(chan error, 1)
	go func() {
		responded <- request.Respond(context.Background(), providers.InteractionResponse{Decision: 0})
	}()
	select {
	case err := <-responded:
		t.Fatalf("response returned before handle settlement: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	<-handled
	if err := <-responded; !errors.Is(err, providers.ErrInteractionClosed) {
		t.Fatalf("response error = %v, want provider interaction closed", err)
	}
	if got := handle.canceled.Load(); got != 1 {
		t.Fatalf("canceled handle calls = %d, want one", got)
	}
	if stdin.Len() != 0 {
		t.Fatalf("native response written after stop: %q", stdin.String())
	}
}

func TestRuntimeSanitizesEveryRelayedDisplayField(t *testing.T) {
	t.Parallel()

	unsafe := strings.Repeat("U0001f642", 250) + "\n\x1b[31m\u202espoof"
	requests := make(chan providers.Interaction, 4)
	runtime := New(&bytes.Buffer{}, Config{Interactions: true}, Callbacks{Interaction: func(request providers.Interaction) providers.InteractionHandle {
		requests <- request
		return &recordingInteractionHandle{}
	}})
	handleRequest := func(id int, method string, params map[string]any) providers.Interaction {
		t.Helper()
		line, err := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
		if err != nil {
			t.Fatal(err)
		}
		runtime.HandleLine(string(line))
		return <-requests
	}

	fileRequest := handleRequest(81, fileChangeApprovalRPC, map[string]any{
		"threadId": "t", "turnId": "u", "itemId": "i", "startedAtMs": 1,
		"reason": "why\nnow", "grantRoot": unsafe,
	})
	assertSafeDisplay(t, fileRequest.Message)
	assertSafeDisplay(t, fileRequest.Context.Reason)
	assertSafeDisplay(t, fileRequest.Context.Detail)

	commandRequest := handleRequest(82, commandApprovalRPC, map[string]any{
		"threadId": "t", "turnId": "u", "itemId": "i", "startedAtMs": 1,
		"availableDecisions": []any{map[string]any{"applyNetworkPolicyAmendment": map[string]any{
			"network_policy_amendment": map[string]any{"host": "bad\nhost", "action": "allow"},
		}}},
	})
	assertSafeDisplay(t, commandRequest.Decisions[0].Label)

	inputRequest := handleRequest(83, toolUserInputRPC, map[string]any{
		"threadId": "t", "turnId": "u", "itemId": "i", "questions": []any{map[string]any{
			"id": "q", "header": "Header\nline", "question": unsafe,
			"options": []any{map[string]any{"label": "Label\tvalue", "description": "Description\rvalue"}},
		}},
	})
	assertSafeDisplay(t, inputRequest.Title)
	assertSafeDisplay(t, inputRequest.Questions[0].Prompt)
	assertSafeDisplay(t, inputRequest.Questions[0].Options[0].Label)
	assertSafeDisplay(t, inputRequest.Questions[0].Options[0].Description)

	mcpRequest := handleRequest(84, mcpElicitationRPC, map[string]any{
		"threadId": "t", "serverName": "Server\nname", "mode": "form", "message": "Message\ttext",
		"requestedSchema": map[string]any{"type": "object", "properties": map[string]any{
			"target": map[string]any{"type": "string", "title": "Target\rname"},
		}},
	})
	assertSafeDisplay(t, mcpRequest.Title)
	assertSafeDisplay(t, mcpRequest.Message)
	assertSafeDisplay(t, mcpRequest.Questions[0].Prompt)
}

func TestRuntimeSerializesConcurrentServerResponses(t *testing.T) {
	t.Parallel()

	stdin := &concurrencyDetectingWriter{}
	requests := make(chan providers.Interaction, 2)
	runtime := New(stdin, Config{Interactions: true}, Callbacks{Interaction: func(request providers.Interaction) providers.InteractionHandle {
		requests <- request
		return &recordingInteractionHandle{}
	}})
	params := `{"threadId":"thread-1","turnId":"turn-1","itemId":"command-1","startedAtMs":1,"availableDecisions":["accept","decline"]}`
	runtime.HandleLine(`{"id":41,"method":"item/commandExecution/requestApproval","params":` + params + `}`)
	runtime.HandleLine(`{"id":42,"method":"item/commandExecution/requestApproval","params":` + params + `}`)
	first, second := <-requests, <-requests

	start := make(chan struct{})
	var responders sync.WaitGroup
	for _, request := range []providers.Interaction{first, second} {
		responders.Add(1)
		go func(request providers.Interaction) {
			defer responders.Done()
			<-start
			if err := request.Respond(context.Background(), providers.InteractionResponse{Decision: 0}); err != nil {
				t.Errorf("respond: %v", err)
			}
		}(request)
	}
	close(start)
	responders.Wait()
	if got := stdin.maxActive.Load(); got != 1 {
		t.Fatalf("concurrent writes = %d, want one", got)
	}
}

func TestRuntimeResponseWriteFailureFailsTurn(t *testing.T) {
	t.Parallel()

	wantErr := errors.New("broken stdin")
	var request providers.Interaction
	handle := &recordingInteractionHandle{}
	var callbackErr error
	runtime := New(errorWriter{err: wantErr}, Config{Interactions: true}, Callbacks{
		Interaction: func(value providers.Interaction) providers.InteractionHandle {
			request = value
			return handle
		},
		Error: func(err error) { callbackErr = err },
	})
	runtime.HandleLine(`{"id":51,"method":"item/fileChange/requestApproval","params":{"threadId":"t","turnId":"u","itemId":"i","startedAtMs":1}}`)
	if request.Respond == nil {
		t.Fatal("interaction was not relayed")
	}
	err := request.Respond(context.Background(), providers.InteractionResponse{Decision: 0})
	if !errors.Is(err, wantErr) {
		t.Fatalf("response error = %v, want %v", err, wantErr)
	}
	if !runtime.Completed() || !errors.Is(callbackErr, wantErr) {
		t.Fatalf("completed = %v, callback error = %v", runtime.Completed(), callbackErr)
	}
	if got := handle.failed.Load(); got != 1 {
		t.Fatalf("failed handle calls = %d, want one", got)
	}
}

func TestRuntimeContextCancellationUnblocksResponseWrite(t *testing.T) {
	t.Parallel()

	stdin := newContextBlockingServerWriter()
	defer close(stdin.release)
	var request providers.Interaction
	var callbackErr error
	runtime := New(stdin, Config{Interactions: true}, Callbacks{
		Interaction: func(value providers.Interaction) providers.InteractionHandle {
			request = value
			return &recordingInteractionHandle{}
		},
		Error: func(err error) { callbackErr = err },
	})
	runtime.HandleLine(`{"id":51,"method":"item/fileChange/requestApproval","params":{"threadId":"t","turnId":"u","itemId":"i","startedAtMs":1}}`)
	ctx, cancel := context.WithCancel(context.Background())
	responseDone := make(chan error, 1)
	go func() {
		responseDone <- request.Respond(ctx, providers.InteractionResponse{Decision: 0})
	}()
	select {
	case <-stdin.blocked:
	case <-time.After(time.Second):
		t.Fatal("interaction response write did not block")
	}
	cancel()
	select {
	case err := <-responseDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("response error = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("context cancellation did not unblock response write")
	}
	if !stdin.Closed() {
		t.Fatal("Codex stdin remained open after canceled response write")
	}
	if callbackErr != nil {
		t.Fatalf("context cancellation reported a protocol failure: %v", callbackErr)
	}
}

func captureInteraction(t *testing.T, id, method, params string) (*Runtime, *bytes.Buffer, providers.Interaction, *recordingInteractionHandle) {
	t.Helper()
	var stdin bytes.Buffer
	var captured providers.Interaction
	handle := &recordingInteractionHandle{}
	runtime := New(&stdin, Config{Interactions: true}, Callbacks{Interaction: func(request providers.Interaction) providers.InteractionHandle {
		captured = request
		return handle
	}})
	runtime.HandleLine(`{"id":` + id + `,"method":"` + method + `","params":` + params + `}`)
	if captured.Respond == nil {
		t.Fatalf("request %q was not relayed; stdin = %q", method, stdin.String())
	}
	if stdin.Len() != 0 {
		t.Fatalf("stdin before response = %q", stdin.String())
	}
	return runtime, &stdin, captured, handle
}

func assertRPCResult(t *testing.T, raw string, id any, result map[string]any) {
	t.Helper()
	lines := rpcLines(t, raw)
	if len(lines) != 1 {
		t.Fatalf("responses = %#v, want one", lines)
	}
	want := map[string]any{"id": id, "result": result}
	if !reflect.DeepEqual(lines[0], want) {
		t.Fatalf("response = %#v, want %#v", lines[0], want)
	}
}

func decisionSummary(decisions []providers.InteractionDecision) string {
	values := make([]string, 0, len(decisions))
	for _, decision := range decisions {
		values = append(values, string(decision.Effect)+"/"+string(decision.Scope))
	}
	return strings.Join(values, ",")
}

func questionKinds(questions []providers.InteractionQuestion) string {
	values := make([]string, 0, len(questions))
	for _, question := range questions {
		values = append(values, string(question.Kind))
	}
	return strings.Join(values, ",")
}

func assertSafeDisplay(t *testing.T, value string) {
	t.Helper()
	if !utf8.ValidString(value) {
		t.Fatalf("display value is not valid UTF-8: %q", value)
	}
	if len(value) > 1024 {
		t.Fatalf("display value has %d bytes, want at most 1024", len(value))
	}
	if strings.IndexFunc(value, unicode.IsControl) >= 0 {
		t.Fatalf("display value contains a control character: %q", value)
	}
	if strings.IndexFunc(value, func(character rune) bool {
		return unicode.Is(unicode.Bidi_Control, character)
	}) >= 0 {
		t.Fatalf("display value contains a bidirectional control: %q", value)
	}
}

type recordingInteractionHandle struct {
	resolved atomic.Int64
	canceled atomic.Int64
	failed   atomic.Int64
}

func (h *recordingInteractionHandle) Resolve()   { h.resolved.Add(1) }
func (h *recordingInteractionHandle) Cancel()    { h.canceled.Add(1) }
func (h *recordingInteractionHandle) Fail(error) { h.failed.Add(1) }

type concurrencyDetectingWriter struct {
	active    atomic.Int64
	maxActive atomic.Int64
}

type blockingServerResponseWriter struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

type contextBlockingServerWriter struct {
	blocked   chan struct{}
	closed    chan struct{}
	release   chan struct{}
	blockOnce sync.Once
	closeOnce sync.Once
}

func newContextBlockingServerWriter() *contextBlockingServerWriter {
	return &contextBlockingServerWriter{
		blocked: make(chan struct{}), closed: make(chan struct{}), release: make(chan struct{}),
	}
}

func (w *contextBlockingServerWriter) Write([]byte) (int, error) {
	w.blockOnce.Do(func() { close(w.blocked) })
	select {
	case <-w.closed:
		return 0, io.ErrClosedPipe
	case <-w.release:
		return 0, nil
	}
}

func (w *contextBlockingServerWriter) Close() error {
	w.closeOnce.Do(func() { close(w.closed) })
	return nil
}

func (w *contextBlockingServerWriter) Closed() bool {
	select {
	case <-w.closed:
		return true
	default:
		return false
	}
}

func (w *blockingServerResponseWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.started) })
	<-w.release
	return len(p), nil
}

type errorWriter struct{ err error }

func (w errorWriter) Write([]byte) (int, error) { return 0, w.err }

func (w *concurrencyDetectingWriter) Write(p []byte) (int, error) {
	active := w.active.Add(1)
	defer w.active.Add(-1)
	for {
		maximum := w.maxActive.Load()
		if active <= maximum || w.maxActive.CompareAndSwap(maximum, active) {
			break
		}
	}
	time.Sleep(10 * time.Millisecond)
	return len(p), nil
}
