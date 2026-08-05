package a3

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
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
