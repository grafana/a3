package a3

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/grafana/a3/internal/providers"
	providercodex "github.com/grafana/a3/internal/providers/codex"
)

func TestPiInteractionRelayContinuesConversation(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	hooks := &recordingConversationHooks{name: "privacy"}
	client, cleanup := newTestClient(withProcessRunner(fake), WithHook(hooks.Hook))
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

	waitDone := make(chan struct {
		result Result
		err    error
	}, 1)
	go func() {
		result, waitErr := conversation.Wait(context.Background())
		waitDone <- struct {
			result Result
			err    error
		}{result: result, err: waitErr}
	}()
	commands = waitForRPCCommands(t, process.stdin, 3)
	stateID, _ := commands[2]["id"].(string)
	process.stdout.WriteString(`{"id":"` + stateID + `","type":"response","command":"get_state","success":true,"data":{"sessionId":"pi-session-1"}}` + "\n")
	waitForClosedStdin(t, process.stdin)
	process.finish(nil)
	finished := <-waitDone
	if finished.err != nil {
		t.Fatal(finished.err)
	}
	assertManagedProtocolPrivate(t, finished.result, hooks, "dialog-1", `"extension_ui_request"`, promptID, stateID)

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

func TestInteractionDeadlineBoundsBlockedProviderCancellation(t *testing.T) {
	t.Parallel()

	conversation := newActivityTestProcess()
	conversation.req.Provider = Pi
	conversation.capabilities.Interactions = true
	conversation.interactions = newInteractionBroker(conversation)
	stream := conversation.Stream(context.Background())
	respondStarted := make(chan struct{})
	respondCanceled := make(chan struct{})
	release := make(chan struct{})
	defer close(release)

	conversation.registerProviderInteraction(providers.Interaction{
		Kind:     providers.InteractionKindQuestion,
		Title:    "Name",
		Deadline: time.Now().Add(25 * time.Millisecond),
		Questions: []providers.InteractionQuestion{{
			Prompt: "Name", Kind: providers.InteractionQuestionText, Required: true,
		}},
		Respond: func(ctx context.Context, _ providers.InteractionResponse) error {
			close(respondStarted)
			select {
			case <-ctx.Done():
				close(respondCanceled)
				return ctx.Err()
			case <-release:
				return nil
			}
		},
	})
	pending := waitForInteractionState(t, stream, InteractionStatePending)
	terminal := waitForInteractionState(t, stream, InteractionStateCanceled)
	if terminal.ID != pending.ID {
		t.Fatalf("terminal ID = %q, want %q", terminal.ID, pending.ID)
	}
	select {
	case <-respondStarted:
	case <-time.After(time.Second):
		t.Fatal("provider cancellation did not start")
	}
	select {
	case <-respondCanceled:
	case <-time.After(time.Second):
		t.Fatal("blocked provider cancellation did not observe a bounded context")
	}
}

func TestInteractionDeadlineCancelsBlockedClaimedResponse(t *testing.T) {
	t.Parallel()

	conversation := newActivityTestProcess()
	conversation.req.Provider = Pi
	conversation.capabilities.Interactions = true
	conversation.interactions = newInteractionBroker(conversation)
	stream := conversation.Stream(context.Background())
	respondStarted := make(chan struct{})
	release := make(chan struct{})
	defer close(release)

	conversation.registerProviderInteraction(providers.Interaction{
		Kind:     providers.InteractionKindQuestion,
		Title:    "Name",
		Deadline: time.Now().Add(100 * time.Millisecond),
		Questions: []providers.InteractionQuestion{{
			Prompt: "Name", Kind: providers.InteractionQuestionText, Required: true,
		}},
		Respond: func(ctx context.Context, _ providers.InteractionResponse) error {
			close(respondStarted)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-release:
				return nil
			}
		},
	})
	pending := waitForInteractionState(t, stream, InteractionStatePending)
	responseDone := make(chan error, 1)
	go func() {
		responseDone <- conversation.RespondInteraction(context.Background(), InteractionResponse{
			ID: pending.ID,
			Answers: []InteractionAnswer{{
				QuestionID: pending.Questions[0].ID, Values: []string{"Ada"},
			}},
		})
	}()
	select {
	case <-respondStarted:
	case <-time.After(time.Second):
		t.Fatal("provider response did not start")
	}
	terminal := waitForInteractionState(t, stream, InteractionStateCanceled)
	if terminal.ID != pending.ID {
		t.Fatalf("terminal ID = %q, want %q", terminal.ID, pending.ID)
	}
	select {
	case err := <-responseDone:
		if !errors.Is(err, ErrInteractionClosed) {
			t.Fatalf("response error = %v, want ErrInteractionClosed", err)
		}
	case <-time.After(time.Second):
		t.Fatal("blocked claimed response did not return after its deadline")
	}
}

func TestInteractionCallerCancellationPublishesCanceled(t *testing.T) {
	t.Parallel()

	conversation := newActivityTestProcess()
	conversation.req.Provider = Pi
	conversation.capabilities.Interactions = true
	conversation.interactions = newInteractionBroker(conversation)
	stream := conversation.Stream(context.Background())
	respondStarted := make(chan struct{})

	conversation.registerProviderInteraction(providers.Interaction{
		Kind:  providers.InteractionKindQuestion,
		Title: "Name",
		Questions: []providers.InteractionQuestion{{
			Prompt: "Name", Kind: providers.InteractionQuestionText, Required: true,
		}},
		Respond: func(ctx context.Context, _ providers.InteractionResponse) error {
			close(respondStarted)
			<-ctx.Done()
			return ctx.Err()
		},
	})
	pending := waitForInteractionState(t, stream, InteractionStatePending)
	ctx, cancel := context.WithCancel(context.Background())
	responseDone := make(chan error, 1)
	go func() {
		responseDone <- conversation.RespondInteraction(ctx, InteractionResponse{
			ID: pending.ID,
			Answers: []InteractionAnswer{{
				QuestionID: pending.Questions[0].ID, Values: []string{"Ada"},
			}},
		})
	}()
	<-respondStarted
	cancel()
	if err := <-responseDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("response error = %v, want context.Canceled", err)
	}
	terminal := waitForInteractionState(t, stream, InteractionStateCanceled)
	if terminal.ID != pending.ID {
		t.Fatalf("terminal ID = %q, want %q", terminal.ID, pending.ID)
	}
}

func TestInteractionBrokerCloseWaitsForDeadlineWork(t *testing.T) {
	t.Parallel()

	conversation := newActivityTestProcess()
	conversation.req.Provider = Pi
	broker := newInteractionBroker(conversation)
	conversation.interactions = broker
	respondStarted := make(chan struct{})
	release := make(chan struct{})
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()

	broker.register(providers.Interaction{
		Kind:     providers.InteractionKindQuestion,
		Title:    "Name",
		Deadline: time.Now().Add(25 * time.Millisecond),
		Respond: func(context.Context, providers.InteractionResponse) error {
			close(respondStarted)
			<-release
			return nil
		},
	})
	select {
	case <-respondStarted:
	case <-time.After(time.Second):
		t.Fatal("deadline work did not start")
	}

	closeDone := make(chan struct{})
	go func() {
		broker.close()
		close(closeDone)
	}()
	select {
	case <-closeDone:
		t.Fatal("broker close returned before deadline work exited")
	case <-time.After(25 * time.Millisecond):
	}
	close(release)
	released = true
	select {
	case <-closeDone:
	case <-time.After(time.Second):
		t.Fatal("broker close did not return after deadline work exited")
	}
}

func TestInteractionBrokerCloseWaitsForTerminalPublication(t *testing.T) {
	t.Parallel()

	conversation := newActivityTestProcess()
	conversation.req.Provider = Pi
	broker := newInteractionBroker(conversation)
	conversation.interactions = broker
	broker.register(providers.Interaction{
		Kind:  providers.InteractionKindQuestion,
		Title: "Name",
		Questions: []providers.InteractionQuestion{{
			Prompt: "Name", Kind: providers.InteractionQuestionText, Required: true,
		}},
		Respond: func(context.Context, providers.InteractionResponse) error { return nil },
	})
	broker.mu.Lock()
	event := cloneInteractionEvent(broker.entries[broker.order[0]].event)
	broker.mu.Unlock()

	conversation.streamMu.Lock()
	streamLocked := true
	defer func() {
		if streamLocked {
			conversation.streamMu.Unlock()
		}
	}()
	responseDone := make(chan error, 1)
	go func() {
		responseDone <- broker.respond(context.Background(), InteractionResponse{
			ID: event.ID,
			Answers: []InteractionAnswer{{
				QuestionID: event.Questions[0].ID, Values: []string{"Ada"},
			}},
		})
	}()
	deadline := time.Now().Add(time.Second)
	for {
		broker.mu.Lock()
		terminal := broker.entries[event.ID].terminal
		broker.mu.Unlock()
		if terminal {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("response did not reach terminal publication")
		}
		time.Sleep(time.Millisecond)
	}

	closeDone := make(chan struct{})
	go func() {
		broker.close()
		close(closeDone)
	}()
	select {
	case <-closeDone:
		t.Fatal("broker close returned before terminal event publication")
	case <-time.After(25 * time.Millisecond):
	}
	conversation.streamMu.Unlock()
	streamLocked = false
	if err := <-responseDone; err != nil {
		t.Fatal(err)
	}
	select {
	case <-closeDone:
	case <-time.After(time.Second):
		t.Fatal("broker close did not return after terminal event publication")
	}
}

func TestInteractionBrokerCloseWaitsForPendingPublication(t *testing.T) {
	t.Parallel()

	conversation := newActivityTestProcess()
	conversation.req.Provider = Pi
	broker := newInteractionBroker(conversation)
	conversation.interactions = broker
	conversation.streamMu.Lock()
	streamLocked := true
	defer func() {
		if streamLocked {
			conversation.streamMu.Unlock()
		}
	}()
	registerDone := make(chan struct{})
	go func() {
		broker.register(providers.Interaction{
			Kind:  providers.InteractionKindQuestion,
			Title: "Name",
		})
		close(registerDone)
	}()

	deadline := time.Now().Add(time.Second)
	for {
		broker.mu.Lock()
		inserted := len(broker.order) == 1
		broker.mu.Unlock()
		if inserted {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("registration did not insert the interaction")
		}
		time.Sleep(time.Millisecond)
	}
	closeDone := make(chan struct{}, 2)
	for range 2 {
		go func() {
			broker.close()
			closeDone <- struct{}{}
		}()
	}
	for {
		broker.mu.Lock()
		closed := broker.closed
		terminal := broker.entries[broker.order[0]].terminal
		broker.mu.Unlock()
		if closed {
			if terminal {
				t.Fatal("close terminalized an interaction before its pending event was published")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("broker close did not begin")
		}
		time.Sleep(time.Millisecond)
	}
	conversation.streamMu.Unlock()
	streamLocked = false
	select {
	case <-registerDone:
	case <-time.After(time.Second):
		t.Fatal("registration did not finish")
	}
	for range 2 {
		select {
		case <-closeDone:
		case <-time.After(time.Second):
			t.Fatal("broker close did not finish")
		}
	}

	conversation.streamMu.Lock()
	events := append([]StreamEvent(nil), conversation.streamEvents...)
	conversation.streamMu.Unlock()
	if len(events) != 2 {
		t.Fatalf("stream events = %#v, want pending then canceled", events)
	}
	pending, pendingOK := events[0].(InteractionEvent)
	canceled, canceledOK := events[1].(InteractionEvent)
	if !pendingOK || !canceledOK || pending.State != InteractionStatePending || canceled.State != InteractionStateCanceled {
		t.Fatalf("stream events = %#v, want pending then canceled", events)
	}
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
	result, waitErr := conversation.Wait(context.Background())
	if !errors.Is(waitErr, ErrStopped) {
		t.Fatalf("Wait error = %v, want ErrStopped", waitErr)
	}
	if strings.Contains(result.Stderr, "unexpected pi rpc EOF") {
		t.Fatalf("expected shutdown leaked a protocol failure to stderr: %q", result.Stderr)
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

func TestCodexForceStopBypassesBlockedGracefulProtocol(t *testing.T) {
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
	subprocess := fake.waitForProcess(t)
	stdin := newKillUnblocksWriteCloser(4)
	defer stdin.releaseKill()
	defer func() {
		subprocess.stdout.Close()
		subprocess.stderr.Close()
		select {
		case subprocess.done <- errors.New("test cleanup"):
		default:
		}
	}()
	conversation.codexRPC = providercodex.NewRuntime(stdin, providercodex.RuntimeConfig{
		Interactions: true,
	}, providercodex.RuntimeCallbacks{
		Interaction: conversation.providerInteractionCallback(),
	})
	if err := conversation.codexRPC.Start(); err != nil {
		t.Fatal(err)
	}
	conversation.codexRPC.HandleLine(`{"id":1,"result":{}}`)
	conversation.codexRPC.HandleLine(`{"id":2,"result":{"thread":{"id":"thread-1"}}}`)
	conversation.codexRPC.HandleLine(`{"id":3,"result":{"turn":{"id":"turn-1"}}}`)
	stream := conversation.Stream(context.Background())
	conversation.codexRPC.HandleLine(`{"id":51,"method":"item/fileChange/requestApproval","params":{"threadId":"thread-1","turnId":"turn-1","itemId":"item-1","startedAtMs":1}}`)
	pending := waitForInteractionState(t, stream, InteractionStatePending)
	respondDone := make(chan error, 1)
	go func() {
		respondDone <- conversation.RespondInteraction(context.Background(), InteractionResponse{
			ID: pending.ID, DecisionID: pending.Decisions[0].ID,
		})
	}()
	select {
	case <-stdin.blocked:
	case <-time.After(time.Second):
		t.Fatal("Codex interaction response did not block")
	}

	gracefulCtx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	gracefulDone := make(chan error, 1)
	go func() { gracefulDone <- conversation.Stop(gracefulCtx, false) }()
	select {
	case <-stdin.closeStarted:
	case <-time.After(time.Second):
		t.Fatal("graceful Stop did not begin closing the blocked transport")
	}
	<-gracefulCtx.Done()
	select {
	case stopErr := <-gracefulDone:
		t.Fatalf("graceful Stop returned before force escalation: %v", stopErr)
	default:
	}

	go func() {
		<-subprocess.killCh
		stdin.releaseKill()
		subprocess.finish(errors.New("killed"))
	}()
	forceDone := make(chan error, 1)
	go func() { forceDone <- conversation.Stop(context.Background(), true) }()
	select {
	case err := <-forceDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("force Stop could not bypass the blocked graceful protocol path")
	}
	select {
	case <-gracefulDone:
	case <-time.After(time.Second):
		t.Fatal("graceful Stop did not return after force escalation")
	}
	result, waitErr := conversation.Wait(context.Background())
	if !errors.Is(waitErr, ErrStopped) {
		t.Fatalf("Wait error = %v, want ErrStopped", waitErr)
	}
	if strings.Contains(result.Stderr, "interrupt codex turn") || strings.Contains(result.Stderr, "context deadline") {
		t.Fatalf("expected shutdown leaked a protocol failure to stderr: %q", result.Stderr)
	}
	if err := <-respondDone; !errors.Is(err, ErrInteractionClosed) {
		t.Fatalf("interaction response error = %v, want ErrInteractionClosed", err)
	}
	if !subprocess.killed {
		t.Fatal("force Stop did not kill the subprocess")
	}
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
	hooks := &recordingConversationHooks{name: "privacy"}
	client, cleanup := newTestClient(withProcessRunner(fake), WithHook(hooks.Hook))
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
	result, err := conversation.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	assertManagedProtocolPrivate(t, result, hooks, "command-1", "requestApproval", "availableDecisions")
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

func TestClaudeInteractionRelayKeepsControlProtocolPrivate(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{
		Provider: Claude, Prompt: "inspect the repository", Interactions: InteractionRelay,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !conversation.Capabilities.Interactions || !conversation.Capabilities.FollowUp {
		t.Fatalf("capabilities = %#v, want interactions and follow-up", conversation.Capabilities)
	}
	process := fake.waitForProcess(t)
	if !containsCommandArgs(process.spec.Args, "--permission-prompt-tool", "stdio") {
		t.Fatalf("Claude args = %#v, want stdio permission callback", process.spec.Args)
	}
	stream := conversation.Stream(context.Background())
	commands := waitForRPCCommands(t, process.stdin, 1)
	initializeID, _ := commands[0]["request_id"].(string)

	waitDone := make(chan struct {
		result Result
		err    error
	}, 1)
	go func() {
		result, waitErr := conversation.Wait(context.Background())
		waitDone <- struct {
			result Result
			err    error
		}{result: result, err: waitErr}
	}()
	time.Sleep(5 * time.Millisecond)
	if process.stdin.Closed() {
		t.Fatal("Wait closed Claude stdin before control requests could settle")
	}

	process.stdout.WriteString(`{"type":"control_response","response":{"subtype":"success","request_id":"` + initializeID + `","response":{"commands":[],"agents":[],"output_style":"default"}}}` + "\n")
	commands = waitForRPCCommands(t, process.stdin, 2)
	if commands[1]["type"] != "user" {
		t.Fatalf("second Claude write = %#v, want user message", commands[1])
	}
	process.stdout.WriteString(`{"type":"control_request","request_id":"private-permission-id","request":{"subtype":"can_use_tool","tool_name":"Bash","display_name":"Bash","input":{"command":"go test ./..."},"description":"Run tests","permission_suggestions":[],"blocked_path":null,"decision_reason":"Command requires approval","tool_use_id":"private-tool-id"}}` + "\n")
	pending := waitForInteractionState(t, stream, InteractionStatePending)
	if pending.Provider != Claude || pending.Kind != InteractionKindPermission || pending.Context.Command != "go test ./..." {
		t.Fatalf("pending = %#v", pending)
	}
	encodedPending := fmt.Sprintf("%#v", pending)
	if strings.Contains(encodedPending, "private-permission-id") || strings.Contains(encodedPending, "private-tool-id") {
		t.Fatalf("native Claude IDs escaped in pending event: %s", encodedPending)
	}
	if err := conversation.RespondInteraction(context.Background(), InteractionResponse{
		ID: pending.ID, DecisionID: pending.Decisions[0].ID,
	}); err != nil {
		t.Fatal(err)
	}
	commands = waitForRPCCommands(t, process.stdin, 3)
	responseWrapper, _ := commands[2]["response"].(map[string]any)
	if responseWrapper["request_id"] != "private-permission-id" {
		t.Fatalf("control response = %#v", commands[2])
	}
	wireResponse, _ := responseWrapper["response"].(map[string]any)
	if wireResponse["behavior"] != "allow" {
		t.Fatalf("wire response = %#v, want allow", wireResponse)
	}
	terminal := waitForInteractionState(t, stream, InteractionStateResolved)
	if terminal.ID != pending.ID {
		t.Fatalf("terminal ID = %q, want %q", terminal.ID, pending.ID)
	}

	process.stdout.WriteString(`{"type":"stream_event","session_id":"claude-session-1","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"done"}}}` + "\n")
	process.stdout.WriteString(`{"type":"result","subtype":"success","session_id":"claude-session-1","is_error":false,"result":"done"}` + "\n")
	waitForClosedStdin(t, process.stdin)
	process.finish(nil)
	finished := <-waitDone
	if finished.err != nil {
		t.Fatal(finished.err)
	}
	if finished.result.Message != "done" || finished.result.Continuation != "claude-session-1" {
		t.Fatalf("result = %#v", finished.result)
	}
	if finished.result.Output != "" || strings.Contains(finished.result.Stderr, "private-") {
		t.Fatalf("native Claude wire data escaped into result: %#v", finished.result)
	}
}

func TestClaudeFormValidationAllowsCorrectedRetry(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{
		Provider: Claude, Prompt: "configure deployment", Interactions: InteractionRelay,
	})
	if err != nil {
		t.Fatal(err)
	}
	process := fake.waitForProcess(t)
	stream := conversation.Stream(context.Background())
	commands := waitForRPCCommands(t, process.stdin, 1)
	initializeID, _ := commands[0]["request_id"].(string)
	process.stdout.WriteString(`{"type":"control_response","response":{"subtype":"success","request_id":"` + initializeID + `","response":{}}}` + "\n")
	waitForRPCCommands(t, process.stdin, 2)
	if err := conversation.Input().Close(); err != nil {
		t.Fatal(err)
	}
	initialWrites := process.stdin.String()

	process.stdout.WriteString(`{"type":"control_request","request_id":"private-form-id","request":{"subtype":"elicitation","mcp_server_name":"deployments","message":"Configure","mode":"form","requested_schema":{"type":"object","required":["count"],"properties":{"count":{"type":"integer","minimum":1,"maximum":5}}}}}` + "\n")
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
	commands = waitForRPCCommands(t, process.stdin, 3)
	want := map[string]any{
		"type": "control_response",
		"response": map[string]any{
			"subtype": "success", "request_id": "private-form-id",
			"response": map[string]any{"action": "accept", "content": map[string]any{"count": float64(3)}},
		},
	}
	if !reflect.DeepEqual(commands[2], want) {
		t.Fatalf("Claude form response = %#v, want %#v", commands[2], want)
	}
	terminal := waitForInteractionState(t, stream, InteractionStateResolved)
	if terminal.ID != pending.ID {
		t.Fatalf("terminal ID = %q, want %q", terminal.ID, pending.ID)
	}

	process.stdout.WriteString(`{"type":"result","subtype":"success","session_id":"claude-session-form","is_error":false,"result":"configured"}` + "\n")
	waitForClosedStdin(t, process.stdin)
	process.finish(nil)
	if _, err := conversation.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestClaudeConversationInputUsesManagedUserMessages(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{Provider: Claude, Prompt: "first"})
	if err != nil {
		t.Fatal(err)
	}
	process := fake.waitForProcess(t)
	commands := waitForRPCCommands(t, process.stdin, 1)
	initializeID, _ := commands[0]["request_id"].(string)
	process.stdout.WriteString(`{"type":"control_response","response":{"subtype":"success","request_id":"` + initializeID + `","response":{}}}` + "\n")
	waitForRPCCommands(t, process.stdin, 2)

	input := conversation.Input()
	if _, err := io.WriteString(input, "follow up"); err != nil {
		t.Fatal(err)
	}
	commands = waitForRPCCommands(t, process.stdin, 3)
	if commands[2]["type"] != "user" {
		t.Fatalf("follow-up write = %#v, want managed user record", commands[2])
	}
	message, _ := commands[2]["message"].(map[string]any)
	if message["content"] != "follow up" {
		t.Fatalf("follow-up message = %#v", message)
	}
	if err := input.Close(); err != nil {
		t.Fatal(err)
	}
	if process.stdin.Closed() {
		t.Fatal("logical input close prematurely closed Claude control transport")
	}
	process.stdout.WriteString(`{"type":"result","subtype":"success","session_id":"session-1","is_error":false,"result":"first finished"}` + "\n")
	if process.stdin.Closed() {
		t.Fatal("first result closed Claude input with a follow-up turn outstanding")
	}
	process.stdout.WriteString(`{"type":"result","subtype":"success","session_id":"session-2","is_error":false,"result":"finished"}` + "\n")
	waitForClosedStdin(t, process.stdin)
	process.finish(nil)
	if _, err := conversation.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func containsCommandArgs(args []string, want ...string) bool {
	for index := 0; index+len(want) <= len(args); index++ {
		if reflect.DeepEqual(args[index:index+len(want)], want) {
			return true
		}
	}
	return false
}

type killUnblocksWriteCloser struct {
	mu           sync.Mutex
	writes       int
	blockAt      int
	blocked      chan struct{}
	closeStarted chan struct{}
	killed       chan struct{}
	blockOnce    sync.Once
	closeOnce    sync.Once
	killOnce     sync.Once
}

func newKillUnblocksWriteCloser(blockAt int) *killUnblocksWriteCloser {
	return &killUnblocksWriteCloser{
		blockAt: blockAt, blocked: make(chan struct{}),
		closeStarted: make(chan struct{}), killed: make(chan struct{}),
	}
}

func (w *killUnblocksWriteCloser) Write(data []byte) (int, error) {
	w.mu.Lock()
	if w.writes < w.blockAt {
		w.writes++
		w.mu.Unlock()
		return len(data), nil
	}
	w.mu.Unlock()
	w.blockOnce.Do(func() { close(w.blocked) })
	<-w.killed
	return 0, io.ErrClosedPipe
}

func (w *killUnblocksWriteCloser) Close() error {
	w.closeOnce.Do(func() {
		close(w.closeStarted)
		<-w.killed
	})
	return nil
}

func (w *killUnblocksWriteCloser) releaseKill() {
	w.killOnce.Do(func() { close(w.killed) })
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

func assertManagedProtocolPrivate(t *testing.T, result Result, hooks *recordingConversationHooks, privateValues ...string) {
	t.Helper()
	captured := result.Output + "\n" + result.Stderr
	for _, event := range hooks.eventsSnapshot() {
		captured += "\n" + event.Data
	}
	for _, value := range privateValues {
		if value != "" && strings.Contains(captured, value) {
			t.Fatalf("managed provider protocol value %q escaped into result or hooks: %q", value, captured)
		}
	}
}
