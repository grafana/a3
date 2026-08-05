package a3

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestPiInteractionRelayContinuesConversation(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()

	conversation, err := client.Start(context.Background(), Request{
		Provider:     Pi,
		Prompt:       "check the workspace",
		Interactions: InteractionRelay,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !conversation.Capabilities.Interactions {
		t.Fatal("conversation does not advertise interaction relay")
	}
	process := fake.waitForProcess(t)
	commands := waitForRPCCommands(t, process.stdin, 1)
	promptID, _ := commands[0]["id"].(string)

	stream := conversation.Stream(context.Background())
	process.stdout.WriteString(`{"type":"extension_ui_request","id":"dialog-1","method":"confirm","title":"Continue?","message":"Run the command?"}` + "\n")
	pending := waitForInteractionState(t, stream, InteractionStatePending)
	if pending.ID == "" || pending.ID == "dialog-1" {
		t.Fatalf("public interaction ID = %q, want synthetic opaque ID", pending.ID)
	}
	if pending.Provider != Pi || pending.Kind != InteractionKindQuestion || pending.Title != "Continue?" || pending.Message != "Run the command?" {
		t.Fatalf("pending interaction = %#v", pending)
	}
	if len(pending.Questions) != 1 || pending.Questions[0].Kind != InteractionQuestionConfirm {
		t.Fatalf("questions = %#v, want one confirmation", pending.Questions)
	}

	err = conversation.RespondInteraction(context.Background(), InteractionResponse{
		ID: pending.ID,
		Answers: []InteractionAnswer{{
			QuestionID: pending.Questions[0].ID,
			Values:     []string{"true"},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	commands = waitForRPCCommands(t, process.stdin, 2)
	wantResponse := map[string]any{
		"type":      "extension_ui_response",
		"id":        "dialog-1",
		"confirmed": true,
	}
	if !reflect.DeepEqual(commands[1], wantResponse) {
		t.Fatalf("Pi response = %#v, want %#v", commands[1], wantResponse)
	}

	terminal := waitForInteractionState(t, stream, InteractionStateResolved)
	if terminal.ID != pending.ID {
		t.Fatalf("terminal interaction ID = %q, want %q", terminal.ID, pending.ID)
	}

	process.stdout.WriteString(`{"id":"` + promptID + `","type":"response","command":"prompt","success":true}` + "\n")
	process.stdout.WriteString(`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"done"}]}}` + "\n")
	process.stdout.WriteString(`{"type":"agent_settled"}` + "\n")

	waitDone := make(chan error, 1)
	go func() {
		_, waitErr := conversation.Wait(context.Background())
		waitDone <- waitErr
	}()
	commands = waitForRPCCommands(t, process.stdin, 3)
	stateID, _ := commands[2]["id"].(string)
	process.stdout.WriteString(`{"id":"` + stateID + `","type":"response","command":"get_state","success":true,"data":{"sessionId":"pi-session-1"}}` + "\n")
	waitForClosedStdin(t, process.stdin)
	process.finish(nil)
	if err := <-waitDone; err != nil {
		t.Fatal(err)
	}

	for event := range stream {
		if final, ok := event.(ConversationEvent); ok && final.State != ConversationStateRunning {
			return
		}
	}
	t.Fatal("stream did not publish a terminal conversation event")
}

func TestInvalidInteractionResponseCanBeRetried(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{Provider: Pi, Interactions: InteractionRelay})
	if err != nil {
		t.Fatal(err)
	}
	process := fake.waitForProcess(t)
	stream := conversation.Stream(context.Background())
	process.stdout.WriteString(`{"type":"extension_ui_request","id":"dialog-1","method":"confirm","title":"Continue?"}` + "\n")
	pending := waitForInteractionState(t, stream, InteractionStatePending)

	err = conversation.RespondInteraction(context.Background(), InteractionResponse{
		ID: pending.ID,
		Answers: []InteractionAnswer{{
			QuestionID: pending.Questions[0].ID,
			Values:     []string{"yes"},
		}},
	})
	if !errors.Is(err, ErrInteractionInvalidResponse) {
		t.Fatalf("invalid response error = %v, want ErrInteractionInvalidResponse", err)
	}
	if got := process.stdin.String(); got != "" {
		t.Fatalf("stdin after invalid response = %q, want no provider write", got)
	}

	err = conversation.RespondInteraction(context.Background(), InteractionResponse{
		ID: pending.ID,
		Answers: []InteractionAnswer{{
			QuestionID: pending.Questions[0].ID,
			Values:     []string{"true"},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	waitForInteractionState(t, stream, InteractionStateResolved)
	if got := process.stdin.String(); !strings.Contains(got, `"confirmed":true`) {
		t.Fatalf("stdin after corrected response = %q", got)
	}

	process.finish(nil)
	_, _ = conversation.Wait(context.Background())
}

func TestConcurrentInteractionResponsesWriteOnce(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{Provider: Pi, Interactions: InteractionRelay})
	if err != nil {
		t.Fatal(err)
	}
	process := fake.waitForProcess(t)
	stream := conversation.Stream(context.Background())
	process.stdout.WriteString(`{"type":"extension_ui_request","id":"dialog-1","method":"confirm","title":"Continue?"}` + "\n")
	pending := waitForInteractionState(t, stream, InteractionStatePending)
	response := InteractionResponse{
		ID: pending.ID,
		Answers: []InteractionAnswer{{
			QuestionID: pending.Questions[0].ID,
			Values:     []string{"true"},
		}},
	}

	start := make(chan struct{})
	results := make(chan error, 2)
	var responders sync.WaitGroup
	for range 2 {
		responders.Go(func() {
			<-start
			results <- conversation.RespondInteraction(context.Background(), response)
		})
	}
	close(start)
	responders.Wait()
	close(results)

	succeeded := 0
	closed := 0
	for responseErr := range results {
		switch {
		case responseErr == nil:
			succeeded++
		case errors.Is(responseErr, ErrInteractionClosed):
			closed++
		default:
			t.Fatalf("response error = %v", responseErr)
		}
	}
	if succeeded != 1 || closed != 1 {
		t.Fatalf("response results = %d succeeded, %d closed", succeeded, closed)
	}
	if got := strings.Count(process.stdin.String(), "\n"); got != 1 {
		t.Fatalf("provider writes = %d, want one; stdin = %q", got, process.stdin.String())
	}
	waitForInteractionState(t, stream, InteractionStateResolved)

	process.finish(nil)
	_, _ = conversation.Wait(context.Background())
}

func TestPiInteractionTimeoutCancelsProvider(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{Provider: Pi, Interactions: InteractionRelay})
	if err != nil {
		t.Fatal(err)
	}
	process := fake.waitForProcess(t)
	stream := conversation.Stream(context.Background())
	process.stdout.WriteString(`{"type":"extension_ui_request","id":"dialog-1","method":"input","title":"Name","timeout":25}` + "\n")
	pending := waitForInteractionState(t, stream, InteractionStatePending)
	if pending.Deadline.IsZero() {
		t.Fatal("pending interaction has no provider deadline")
	}
	terminal := waitForInteractionState(t, stream, InteractionStateCanceled)
	if terminal.ID != pending.ID {
		t.Fatalf("terminal interaction ID = %q, want %q", terminal.ID, pending.ID)
	}
	commands := waitForRPCCommands(t, process.stdin, 1)
	want := map[string]any{"type": "extension_ui_response", "id": "dialog-1", "cancelled": true}
	if !reflect.DeepEqual(commands[0], want) {
		t.Fatalf("timeout response = %#v, want %#v", commands[0], want)
	}

	process.finish(nil)
	_, _ = conversation.Wait(context.Background())
}

func TestInteractionReplayAndLateResponse(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{Provider: Pi, Interactions: InteractionRelay})
	if err != nil {
		t.Fatal(err)
	}
	process := fake.waitForProcess(t)
	stream := conversation.Stream(context.Background())
	process.stdout.WriteString(`{"type":"extension_ui_request","id":"dialog-1","method":"confirm","title":"Continue?"}` + "\n")
	pending := waitForInteractionState(t, stream, InteractionStatePending)
	response := InteractionResponse{
		ID: pending.ID,
		Answers: []InteractionAnswer{{
			QuestionID: pending.Questions[0].ID,
			Values:     []string{"false"},
		}},
	}
	if err := conversation.RespondInteraction(context.Background(), response); err != nil {
		t.Fatal(err)
	}
	terminal := waitForInteractionState(t, stream, InteractionStateResolved)

	late := conversation.Stream(context.Background())
	replayedPending := waitForInteractionState(t, late, InteractionStatePending)
	replayedTerminal := waitForInteractionState(t, late, InteractionStateResolved)
	if replayedPending.ID != pending.ID || replayedTerminal.ID != terminal.ID {
		t.Fatalf("replayed IDs = %q, %q; want %q", replayedPending.ID, replayedTerminal.ID, pending.ID)
	}
	if err := conversation.RespondInteraction(context.Background(), response); !errors.Is(err, ErrInteractionClosed) {
		t.Fatalf("late response error = %v, want ErrInteractionClosed", err)
	}

	process.finish(nil)
	_, _ = conversation.Wait(context.Background())
}

func TestInteractionEOFPublishesTerminalBeforeConversation(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{Provider: Pi, Interactions: InteractionRelay})
	if err != nil {
		t.Fatal(err)
	}
	process := fake.waitForProcess(t)
	stream := conversation.Stream(context.Background())
	process.stdout.WriteString(`{"type":"extension_ui_request","id":"dialog-1","method":"input","title":"Name"}` + "\n")
	pending := waitForInteractionState(t, stream, InteractionStatePending)
	_ = conversation.Input()

	process.finish(nil)
	_, _ = conversation.Wait(context.Background())
	terminalCount := 0
	for raw := range stream {
		switch event := raw.(type) {
		case InteractionEvent:
			if event.ID == pending.ID && event.State == InteractionStateCanceled {
				terminalCount++
			}
		case ConversationEvent:
			if event.State != ConversationStateRunning && terminalCount != 1 {
				t.Fatalf("terminal conversation arrived after %d terminal interaction events, want one", terminalCount)
			}
		}
	}
	if terminalCount != 1 {
		t.Fatalf("terminal interaction events = %d, want one", terminalCount)
	}
}

func TestStopCancelsPendingInteraction(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{Provider: Pi, Interactions: InteractionRelay})
	if err != nil {
		t.Fatal(err)
	}
	process := fake.waitForProcess(t)
	stream := conversation.Stream(context.Background())
	process.stdout.WriteString(`{"type":"extension_ui_request","id":"dialog-1","method":"input","title":"Name"}` + "\n")
	pending := waitForInteractionState(t, stream, InteractionStatePending)
	go func() {
		<-process.killCh
		process.finish(nil)
	}()
	if err := conversation.Stop(context.Background(), true); err != nil {
		t.Fatal(err)
	}

	terminal := waitForInteractionState(t, stream, InteractionStateCanceled)
	if terminal.ID != pending.ID {
		t.Fatalf("terminal interaction ID = %q, want %q", terminal.ID, pending.ID)
	}
	for raw := range stream {
		if event, ok := raw.(ConversationEvent); ok && event.State != ConversationStateRunning {
			if event.State != ConversationStateStopped {
				t.Fatalf("terminal conversation state = %q, want stopped", event.State)
			}
			return
		}
	}
	t.Fatal("stream did not publish terminal conversation event")
}

func TestDefaultInteractionModeDeniesWithoutPublishing(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{Provider: Pi})
	if err != nil {
		t.Fatal(err)
	}
	if conversation.Capabilities.Interactions {
		t.Fatal("deny-mode conversation advertises interactions")
	}
	process := fake.waitForProcess(t)
	stream := conversation.Stream(context.Background())
	process.stdout.WriteString(`{"type":"extension_ui_request","id":"dialog-1","method":"confirm","title":"Continue?"}` + "\n")
	commands := waitForRPCCommands(t, process.stdin, 1)
	want := map[string]any{"type": "extension_ui_response", "id": "dialog-1", "cancelled": true}
	if !reflect.DeepEqual(commands[0], want) {
		t.Fatalf("automatic response = %#v, want %#v", commands[0], want)
	}
	_ = conversation.Input()
	process.finish(nil)
	_, _ = conversation.Wait(context.Background())
	for raw := range stream {
		if interaction, ok := raw.(InteractionEvent); ok {
			t.Fatalf("deny mode published interaction %#v", interaction)
		}
	}
}

func TestInteractionRelayRejectsEntryPointsWithoutLiveSupportedProtocol(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	tests := []struct {
		name string
		run  func() error
	}{
		{
			name: "Ask",
			run: func() error {
				_, err := client.Ask(context.Background(), Request{Provider: Pi, Interactions: InteractionRelay})
				return err
			},
		},
		{
			name: "StartCommand",
			run: func() error {
				_, err := client.StartCommand(context.Background(), Request{Provider: Pi, Interactions: InteractionRelay}, CommandSpec{Path: "pi"})
				return err
			},
		},
		{
			name: "unsupported provider",
			run: func() error {
				_, err := client.Start(context.Background(), Request{Provider: Gemini, Interactions: InteractionRelay})
				return err
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.run(); !errors.Is(err, ErrInteractionUnsupported) {
				t.Fatalf("error = %v, want ErrInteractionUnsupported", err)
			}
		})
	}
	if got := fake.processCount(); got != 0 {
		t.Fatalf("started processes = %d, want none", got)
	}
}

func TestCodexInteractionRelayPreservesStructuredDecision(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{
		Provider: Codex, Prompt: "check the workspace", Interactions: InteractionRelay,
	})
	if err != nil {
		t.Fatal(err)
	}
	process := fake.waitForProcess(t)
	stream := conversation.Stream(context.Background())

	waitForRPCCommands(t, process.stdin, 1)
	process.stdout.WriteString(`{"id":1,"result":{}}` + "\n")
	commands := waitForRPCCommands(t, process.stdin, 3)
	threadStart := commands[2]
	params, _ := threadStart["params"].(map[string]any)
	if got := params["approvalPolicy"]; got != "on-request" {
		t.Fatalf("approvalPolicy = %#v, want on-request", got)
	}
	process.stdout.WriteString(`{"id":2,"result":{"thread":{"id":"thread-1"}}}` + "\n")
	waitForRPCCommands(t, process.stdin, 4)
	process.stdout.WriteString(`{"id":3,"result":{"turn":{"id":"turn-1"}}}` + "\n")
	process.stdout.WriteString(`{"id":41,"method":"item/commandExecution/requestApproval","params":{"threadId":"thread-1","turnId":"turn-1","itemId":"command-1","startedAtMs":1785960000000,"command":"go test ./...","cwd":"/workspace","reason":"Run tests","availableDecisions":["decline",{"acceptWithExecpolicyAmendment":{"execpolicy_amendment":["go test"]}}]}}` + "\n")

	pending := waitForInteractionState(t, stream, InteractionStatePending)
	if pending.Provider != Codex || pending.Kind != InteractionKindPermission || pending.Context.Command != "go test ./..." || pending.Context.Workdir != "/workspace" {
		t.Fatalf("pending interaction = %#v", pending)
	}
	var persistentID string
	for _, decision := range pending.Decisions {
		if decision.Effect == InteractionDecisionAllow && decision.Scope == InteractionDecisionPersistent {
			persistentID = decision.ID
		}
	}
	if persistentID == "" {
		t.Fatalf("decisions = %#v, want persistent allow", pending.Decisions)
	}
	if err := conversation.RespondInteraction(context.Background(), InteractionResponse{
		ID: pending.ID, DecisionID: persistentID,
	}); err != nil {
		t.Fatal(err)
	}
	commands = waitForRPCCommands(t, process.stdin, 5)
	want := map[string]any{
		"id": float64(41),
		"result": map[string]any{
			"decision": map[string]any{
				"acceptWithExecpolicyAmendment": map[string]any{
					"execpolicy_amendment": []any{"go test"},
				},
			},
		},
	}
	if !reflect.DeepEqual(commands[4], want) {
		t.Fatalf("Codex response = %#v, want %#v", commands[4], want)
	}
	terminal := waitForInteractionState(t, stream, InteractionStateResolved)
	if terminal.ID != pending.ID {
		t.Fatalf("terminal interaction ID = %q, want %q", terminal.ID, pending.ID)
	}

	process.stdout.WriteString(`{"method":"serverRequest/resolved","params":{"threadId":"thread-1","requestId":41}}` + "\n")
	process.stdout.WriteString(`{"method":"turn/completed","params":{"threadId":"thread-1","turn":{"id":"turn-1","status":"completed","items":[]}}}` + "\n")
	process.waitForSignal(t, syscall.SIGTERM)
	process.finish(nil)
	if _, err := conversation.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestCodexServerResolutionClosesPendingInteraction(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{
		Provider: Codex, Interactions: InteractionRelay,
	})
	if err != nil {
		t.Fatal(err)
	}
	process := fake.waitForProcess(t)
	stream := conversation.Stream(context.Background())
	initialWrites := process.stdin.String()
	process.stdout.WriteString(`{"id":"approval-1","method":"item/fileChange/requestApproval","params":{"threadId":"thread-1","turnId":"turn-1","itemId":"patch-1","startedAtMs":1}}` + "\n")
	pending := waitForInteractionState(t, stream, InteractionStatePending)
	process.stdout.WriteString(`{"method":"serverRequest/resolved","params":{"threadId":"thread-1","requestId":"approval-1"}}` + "\n")
	terminal := waitForInteractionState(t, stream, InteractionStateResolved)
	if terminal.ID != pending.ID {
		t.Fatalf("terminal interaction ID = %q, want %q", terminal.ID, pending.ID)
	}
	if err := conversation.RespondInteraction(context.Background(), InteractionResponse{
		ID: pending.ID, DecisionID: pending.Decisions[0].ID,
	}); !errors.Is(err, ErrInteractionClosed) {
		t.Fatalf("response error = %v, want ErrInteractionClosed", err)
	}
	if process.stdin.String() != initialWrites {
		t.Fatalf("provider writes after native resolution = %q, initially %q", process.stdin.String(), initialWrites)
	}

	process.finish(nil)
	_, _ = conversation.Wait(context.Background())
}

func TestCodexFormValidationAllowsCorrectedRetry(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{
		Provider: Codex, Interactions: InteractionRelay,
	})
	if err != nil {
		t.Fatal(err)
	}
	process := fake.waitForProcess(t)
	stream := conversation.Stream(context.Background())
	initialWrites := process.stdin.String()
	process.stdout.WriteString(`{"id":61,"method":"mcpServer/elicitation/request","params":{"threadId":"thread-1","serverName":"deployments","mode":"form","message":"Configure","requestedSchema":{"type":"object","required":["count"],"properties":{"count":{"type":"integer","minimum":1,"maximum":5}}}}}` + "\n")
	pending := waitForInteractionState(t, stream, InteractionStatePending)
	invalid := InteractionResponse{ID: pending.ID, Answers: []InteractionAnswer{{
		QuestionID: pending.Questions[0].ID, Values: []string{"many"},
	}}}
	if err := conversation.RespondInteraction(context.Background(), invalid); !errors.Is(err, ErrInteractionInvalidResponse) {
		t.Fatalf("invalid response error = %v, want ErrInteractionInvalidResponse", err)
	}
	if process.stdin.String() != initialWrites {
		t.Fatalf("provider write after invalid form = %q, initially %q", process.stdin.String(), initialWrites)
	}
	corrected := invalid
	corrected.Answers[0].Values = []string{"3"}
	if err := conversation.RespondInteraction(context.Background(), corrected); err != nil {
		t.Fatal(err)
	}
	commands := waitForRPCCommands(t, process.stdin, 2)
	want := map[string]any{
		"id": float64(61),
		"result": map[string]any{
			"action": "accept", "content": map[string]any{"count": float64(3)},
		},
	}
	if !reflect.DeepEqual(commands[1], want) {
		t.Fatalf("Codex form response = %#v, want %#v", commands[1], want)
	}
	waitForInteractionState(t, stream, InteractionStateResolved)

	process.finish(nil)
	_, _ = conversation.Wait(context.Background())
}

func waitForInteractionState(t *testing.T, stream <-chan StreamEvent, state InteractionState) InteractionEvent {
	t.Helper()
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	for {
		select {
		case raw, ok := <-stream:
			if !ok {
				t.Fatalf("stream closed before interaction state %q", state)
			}
			event, ok := raw.(InteractionEvent)
			if ok && event.State == state {
				return event
			}
		case <-timer.C:
			t.Fatalf("timed out waiting for interaction state %q", state)
		}
	}
}
