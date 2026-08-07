package a3

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestInteractionHandlerPrecedenceAndOrderedDelivery(t *testing.T) {
	fake := newFakeRunner()
	clientEntered := make(chan struct{}, 1)
	overrideEntered := make(chan InteractionEvent, 1)
	release := make(chan struct{})
	client, cleanup := newTestClient(
		withProcessRunner(fake),
		WithInteractionHandler(func(context.Context, InteractionEvent) (InteractionResponse, error) {
			clientEntered <- struct{}{}
			return InteractionResponse{Cancel: true}, nil
		}),
	)
	defer cleanup()

	conversation, err := client.Start(context.Background(), Request{
		Provider: TestEcho,
		InteractionHandler: func(_ context.Context, event InteractionEvent) (InteractionResponse, error) {
			overrideEntered <- event
			<-release
			return InteractionResponse{ChoiceIDs: []string{"allow"}}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	stream := conversation.Stream(context.Background())
	requireStreamEventType[ConversationEvent](t, stream)

	replied := make(chan InteractionResponse, 1)
	conversation.handleProviderInteraction(providerInteraction{
		Event: InteractionEvent{
			ID: "permission-1", Kind: InteractionKindPermission, Title: "Run command",
			Prompt: "Run go test?", Choices: []InteractionChoice{{ID: "allow", Label: "Allow"}},
		},
		Reply: func(_ context.Context, response InteractionResponse) error {
			replied <- response
			return nil
		},
	})

	gotPrompt := <-overrideEntered
	if gotPrompt.Status != StatusRunning || gotPrompt.Response != nil {
		t.Fatalf("handler event = %#v", gotPrompt)
	}
	select {
	case <-clientEntered:
		t.Fatal("client handler ran instead of request override")
	default:
	}

	appended := make(chan struct{})
	go func() {
		conversation.appendStreamDelta("agent", "after")
		close(appended)
	}()
	select {
	case <-appended:
	case <-time.After(time.Second):
		t.Fatal("provider-side stream append blocked behind handler")
	}
	select {
	case event := <-stream:
		t.Fatalf("event delivered while handler was running: %#v", event)
	case <-time.After(20 * time.Millisecond):
	}

	close(release)
	terminal := requireStreamEventType[InteractionEvent](t, stream)
	if terminal.Status != StatusCompleted || !reflect.DeepEqual(terminal.Response, &InteractionResponse{ChoiceIDs: []string{"allow"}}) {
		t.Fatalf("terminal interaction = %#v", terminal)
	}
	text := requireStreamEventType[TextEvent](t, stream)
	if text.Delta != "after" {
		t.Fatalf("text after interaction = %#v", text)
	}
	if got := <-replied; !reflect.DeepEqual(got, InteractionResponse{ChoiceIDs: []string{"allow"}}) {
		t.Fatalf("provider response = %#v", got)
	}

	subprocess.finish(nil)
	if _, err := conversation.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestPermissionAutoreplyOwnsOnlyPermissionInteractions(t *testing.T) {
	fake := newFakeRunner()
	handled := make(chan InteractionEvent, 1)
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{
		Provider:            TestEcho,
		PermissionAutoreply: PermissionAutoreplyApprove,
		InteractionHandler: func(_ context.Context, event InteractionEvent) (InteractionResponse, error) {
			handled <- event
			return InteractionResponse{ChoiceIDs: []string{"two"}}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	stream := conversation.Stream(context.Background())
	requireStreamEventType[ConversationEvent](t, stream)

	permissionReply := make(chan InteractionResponse, 1)
	conversation.handleProviderInteraction(providerInteraction{
		Event: InteractionEvent{
			ID: "permission-1", Kind: InteractionKindPermission,
			Prompt: "git log --oneline; echo ---; git log --oneline",
			Choices: []InteractionChoice{
				{ID: "remember", PermissionEffect: PermissionEffectAllowSession},
				{ID: "once", PermissionEffect: PermissionEffectAllowOnce},
				{ID: "deny", PermissionEffect: PermissionEffectDenyOnce},
			},
		},
		Reply: func(_ context.Context, response InteractionResponse) error {
			permissionReply <- response
			return nil
		},
	})
	if got := <-permissionReply; !reflect.DeepEqual(got, InteractionResponse{ChoiceIDs: []string{"once"}}) {
		t.Fatalf("permission autoreply = %#v", got)
	}
	permissionTerminal := requireStreamEventType[InteractionEvent](t, stream)
	if permissionTerminal.Status != StatusCompleted {
		t.Fatalf("permission terminal = %#v", permissionTerminal)
	}
	select {
	case event := <-handled:
		t.Fatalf("permission reached ordinary handler: %#v", event)
	default:
	}

	selectionReply := make(chan InteractionResponse, 1)
	conversation.handleProviderInteraction(providerInteraction{
		Event: InteractionEvent{ID: "selection-1", Kind: InteractionKindSelection, Choices: []InteractionChoice{{ID: "two"}}},
		Reply: func(_ context.Context, response InteractionResponse) error {
			selectionReply <- response
			return nil
		},
	})
	if event := <-handled; event.ID != "selection-1" {
		t.Fatalf("handler event = %#v", event)
	}
	if got := <-selectionReply; !reflect.DeepEqual(got, InteractionResponse{ChoiceIDs: []string{"two"}}) {
		t.Fatalf("selection response = %#v", got)
	}

	subprocess.finish(nil)
	if _, err := conversation.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestPermissionAutoreplyRejectsAmbiguousChoiceAndFailsWait(t *testing.T) {
	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{
		Provider:            TestEcho,
		PermissionAutoreply: PermissionAutoreplyApprove,
	})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	providerReply := make(chan InteractionResponse, 1)
	conversation.handleProviderInteraction(providerInteraction{
		Event: InteractionEvent{
			ID: "permission-secret-command", Kind: InteractionKindPermission, Prompt: "do not expose me",
			Choices: []InteractionChoice{
				{ID: "one", PermissionEffect: PermissionEffectAllowOnce},
				{ID: "also-one", PermissionEffect: PermissionEffectAllowOnce},
			},
		},
		Reply: func(_ context.Context, response InteractionResponse) error {
			providerReply <- response
			return nil
		},
	})
	if got := <-providerReply; !got.Cancel {
		t.Fatalf("provider response = %#v, want safe cancellation", got)
	}
	subprocess.finish(nil)
	_, err = conversation.Wait(context.Background())
	if !errors.Is(err, ErrPermissionAutoreplyUnresolvable) {
		t.Fatalf("Wait error = %v", err)
	}
	if strings.Contains(err.Error(), "do not expose me") {
		t.Fatalf("Wait error exposed prompt: %v", err)
	}

	stream := conversation.Stream(context.Background())
	requireStreamEventType[ConversationEvent](t, stream)
	terminal := requireStreamEventType[InteractionEvent](t, stream)
	if terminal.Status != StatusFailed || terminal.Response != nil {
		t.Fatalf("terminal interaction = %#v", terminal)
	}
}

func TestPermissionAutoreplyTransportFailureFailsWait(t *testing.T) {
	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{Provider: TestEcho, PermissionAutoreply: PermissionAutoreplyDeny})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	conversation.handleProviderInteraction(providerInteraction{
		Event: InteractionEvent{
			ID: "transport-1", Kind: InteractionKindPermission,
			Choices: []InteractionChoice{{ID: "deny", PermissionEffect: PermissionEffectDenyOnce}},
		},
		Reply: func(context.Context, InteractionResponse) error { return errors.New("native details") },
	})
	waitForInteractionPhase(t, conversation, "transport-1", interactionPhaseTerminal)
	subprocess.finish(nil)
	_, err = conversation.Wait(context.Background())
	if !errors.Is(err, ErrInteractionTransport) || strings.Contains(err.Error(), "native details") {
		t.Fatalf("Wait error = %v, want sanitized transport error", err)
	}
}

func TestPermissionAutoreplyDoesNotFailForProviderCancelledPrompt(t *testing.T) {
	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{Provider: TestEcho, PermissionAutoreply: PermissionAutoreplyApprove})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	canceled := make(chan struct{})
	close(canceled)
	conversation.handleProviderInteraction(providerInteraction{
		Event: InteractionEvent{
			ID: "cancelled-1", Kind: InteractionKindPermission,
			Choices: []InteractionChoice{{ID: "allow", PermissionEffect: PermissionEffectAllowOnce}},
		},
		Canceled: canceled,
		Reply: func(context.Context, InteractionResponse) error {
			t.Fatal("provider-cancelled prompt received a reply")
			return nil
		},
	})
	subprocess.finish(nil)
	if _, err := conversation.Wait(context.Background()); err != nil {
		t.Fatalf("Wait error = %v", err)
	}
}

func TestPermissionAutoreplyChoiceSelection(t *testing.T) {
	tests := []struct {
		name    string
		setting PermissionAutoreply
		choices []InteractionChoice
		wantID  string
		wantErr bool
	}{
		{name: "approve once before turn", setting: PermissionAutoreplyApprove, choices: []InteractionChoice{{ID: "turn", PermissionEffect: PermissionEffectAllowTurn}, {ID: "once", PermissionEffect: PermissionEffectAllowOnce}}, wantID: "once"},
		{name: "approve turn fallback", setting: PermissionAutoreplyApprove, choices: []InteractionChoice{{ID: "session", PermissionEffect: PermissionEffectAllowSession}, {ID: "turn", PermissionEffect: PermissionEffectAllowTurn}}, wantID: "turn"},
		{name: "deny once", setting: PermissionAutoreplyDeny, choices: []InteractionChoice{{ID: "always", PermissionEffect: PermissionEffectDenyAlways}, {ID: "once", PermissionEffect: PermissionEffectDenyOnce}}, wantID: "once"},
		{name: "never persistent approval", setting: PermissionAutoreplyApprove, choices: []InteractionChoice{{ID: "session", PermissionEffect: PermissionEffectAllowSession}, {ID: "always", PermissionEffect: PermissionEffectAllowAlways}}, wantErr: true},
		{name: "never persistent denial", setting: PermissionAutoreplyDeny, choices: []InteractionChoice{{ID: "always", PermissionEffect: PermissionEffectDenyAlways}}, wantErr: true},
		{name: "ambiguous", setting: PermissionAutoreplyApprove, choices: []InteractionChoice{{ID: "a", PermissionEffect: PermissionEffectAllowOnce}, {ID: "b", PermissionEffect: PermissionEffectAllowOnce}}, wantErr: true},
		{name: "ambiguous once does not fall back to turn", setting: PermissionAutoreplyApprove, choices: []InteractionChoice{{ID: "a", PermissionEffect: PermissionEffectAllowOnce}, {ID: "b", PermissionEffect: PermissionEffectAllowOnce}, {ID: "turn", PermissionEffect: PermissionEffectAllowTurn}}, wantErr: true},
		{name: "unknown", setting: PermissionAutoreplyApprove, choices: []InteractionChoice{{ID: "allow"}}, wantErr: true},
		{name: "empty choice id", setting: PermissionAutoreplyApprove, choices: []InteractionChoice{{PermissionEffect: PermissionEffectAllowOnce}}, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			response, err := permissionAutoreplyResponse(test.setting, InteractionEvent{Kind: InteractionKindPermission, Choices: test.choices})
			if (err != nil) != test.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, test.wantErr)
			}
			if !test.wantErr && !reflect.DeepEqual(response.ChoiceIDs, []string{test.wantID}) {
				t.Fatalf("response = %#v", response)
			}
		})
	}
}

func TestStreamInteractionReplyCompletesExactlyOnceAndReplacesReplay(t *testing.T) {
	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{Provider: TestEcho})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	live := conversation.Stream(context.Background())
	requireStreamEventType[ConversationEvent](t, live)

	var replies atomic.Int32
	conversation.handleProviderInteraction(providerInteraction{
		Event: InteractionEvent{
			ID: "select-1", Kind: InteractionKindSelection, Prompt: "Choose",
			Choices: []InteractionChoice{{ID: "one", Label: "One"}, {ID: "two", Label: "Two"}},
		},
		Reply: func(context.Context, InteractionResponse) error {
			replies.Add(1)
			return nil
		},
	})
	running := requireStreamEventType[InteractionEvent](t, live)
	if running.Status != StatusRunning {
		t.Fatalf("running interaction = %#v", running)
	}
	if err := conversation.InteractionReply(context.Background(), running.ID, InteractionResponse{ChoiceIDs: []string{"two"}}); err != nil {
		t.Fatal(err)
	}
	if err := conversation.InteractionReply(context.Background(), running.ID, InteractionResponse{ChoiceIDs: []string{"one"}}); !errors.Is(err, ErrInteractionCompleted) {
		t.Fatalf("duplicate reply error = %v, want ErrInteractionCompleted", err)
	}
	if replies.Load() != 1 {
		t.Fatalf("provider replies = %d, want 1", replies.Load())
	}
	select {
	case event := <-live:
		t.Fatalf("stream received a second live resolved event: %#v", event)
	case <-time.After(20 * time.Millisecond):
	}

	subprocess.finish(nil)
	if _, err := conversation.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	var interactions []InteractionEvent
	for event := range conversation.Stream(context.Background()) {
		if interaction, ok := event.(InteractionEvent); ok {
			interactions = append(interactions, interaction)
		}
	}
	want := []InteractionEvent{{
		ID: "select-1", Kind: InteractionKindSelection, Status: StatusCompleted, Prompt: "Choose",
		Choices:  []InteractionChoice{{ID: "one", Label: "One"}, {ID: "two", Label: "Two"}},
		Response: &InteractionResponse{ChoiceIDs: []string{"two"}},
	}}
	if !reflect.DeepEqual(interactions, want) {
		t.Fatalf("replayed interactions = %#v, want %#v", interactions, want)
	}
}

func TestInteractionStreamEventsAreClonedForEachSubscriber(t *testing.T) {
	conversation, finish := newInteractionTestConversation(t, nil)
	defer finish()
	first := conversation.Stream(context.Background())
	requireStreamEventType[ConversationEvent](t, first)

	conversation.handleProviderInteraction(providerInteraction{
		Event: InteractionEvent{
			ID: "immutable-1", Choices: []InteractionChoice{{ID: "allow", Label: "Allow"}},
		},
		Reply: func(context.Context, InteractionResponse) error { return nil },
	})
	running := requireStreamEventType[InteractionEvent](t, first)
	running.Choices[0].Label = "mutated"

	second := conversation.Stream(context.Background())
	requireStreamEventType[ConversationEvent](t, second)
	replayedRunning := requireStreamEventType[InteractionEvent](t, second)
	if replayedRunning.Choices[0].Label != "Allow" {
		t.Fatalf("replayed running choice = %q, want isolated copy", replayedRunning.Choices[0].Label)
	}

	if err := conversation.InteractionReply(context.Background(), running.ID, InteractionResponse{ChoiceIDs: []string{"allow"}}); err != nil {
		t.Fatal(err)
	}
	third := conversation.Stream(context.Background())
	requireStreamEventType[ConversationEvent](t, third)
	terminal := requireStreamEventType[InteractionEvent](t, third)
	terminal.Response.ChoiceIDs[0] = "mutated"

	fourth := conversation.Stream(context.Background())
	requireStreamEventType[ConversationEvent](t, fourth)
	replayedTerminal := requireStreamEventType[InteractionEvent](t, fourth)
	if got := replayedTerminal.Response.ChoiceIDs[0]; got != "allow" {
		t.Fatalf("replayed terminal choice = %q, want isolated copy", got)
	}
}

func TestInteractionReplyValidationLeavesPromptRunning(t *testing.T) {
	conversation, finish := newInteractionTestConversation(t, nil)
	defer finish()
	var replies atomic.Int32
	conversation.handleProviderInteraction(providerInteraction{
		Event: InteractionEvent{
			ID: "choice-1", Choices: []InteractionChoice{{ID: "one"}, {ID: "two"}}, AllowText: false,
		},
		Reply: func(context.Context, InteractionResponse) error {
			replies.Add(1)
			return nil
		},
	})

	tests := []InteractionResponse{
		{},
		{Text: "secret-ish"},
		{ChoiceIDs: []string{"missing"}},
		{ChoiceIDs: []string{"one", "two"}},
		{ChoiceIDs: []string{"one", "one"}},
		{ChoiceIDs: []string{"one"}, Cancel: true},
	}
	for _, response := range tests {
		if err := conversation.InteractionReply(context.Background(), "choice-1", response); !errors.Is(err, ErrInteractionInvalid) {
			t.Fatalf("response %#v error = %v, want ErrInteractionInvalid", response, err)
		}
	}
	if err := conversation.InteractionReply(context.Background(), "missing", InteractionResponse{Cancel: true}); !errors.Is(err, ErrInteractionUnknown) {
		t.Fatalf("unknown error = %v, want ErrInteractionUnknown", err)
	}
	if err := conversation.InteractionReply(context.Background(), "choice-1", InteractionResponse{ChoiceIDs: []string{"one"}}); err != nil {
		t.Fatalf("valid retry: %v", err)
	}
	if got := replies.Load(); got != 1 {
		t.Fatalf("provider replies = %d, want only the valid reply", got)
	}
}

func TestSecretInteractionNeverRetainsResponseMaterial(t *testing.T) {
	secret := "do-not-retain"
	conversation, finish := newInteractionTestConversation(t, nil)
	conversation.handleProviderInteraction(providerInteraction{
		Event: InteractionEvent{ID: "secret-1", Kind: InteractionKindText, Prompt: "Token", AllowText: true, Secret: true},
		Reply: func(_ context.Context, response InteractionResponse) error {
			if response.Text != secret {
				t.Fatalf("provider response text = %q", response.Text)
			}
			return nil
		},
	})
	if err := conversation.InteractionReply(context.Background(), "secret-1", InteractionResponse{Text: secret}); err != nil {
		t.Fatal(err)
	}
	finish()

	for event := range conversation.Stream(context.Background()) {
		interaction, ok := event.(InteractionEvent)
		if !ok {
			continue
		}
		if interaction.Status != StatusCompleted || interaction.Response != nil {
			t.Fatalf("secret replay = %#v", interaction)
		}
		if containsInteractionSecret(interaction, secret) {
			t.Fatalf("secret replay contains response material: %#v", interaction)
		}
	}
}

func TestInteractionTransportFailureIsTypedAndSanitized(t *testing.T) {
	secret := "provider echoed do-not-leak"
	conversation, finish := newInteractionTestConversation(t, nil)
	defer finish()
	conversation.handleProviderInteraction(providerInteraction{
		Event: InteractionEvent{ID: "transport-1", AllowText: true, Secret: true},
		Reply: func(context.Context, InteractionResponse) error { return errors.New(secret) },
	})
	err := conversation.InteractionReply(context.Background(), "transport-1", InteractionResponse{Text: secret})
	if !errors.Is(err, ErrInteractionTransport) {
		t.Fatalf("error = %v, want ErrInteractionTransport", err)
	}
	if got := err.Error(); got == "" || containsString(got, secret) {
		t.Fatalf("transport error leaked secret: %q", got)
	}
}

func TestConcurrentInteractionRepliesSendExactlyOnce(t *testing.T) {
	conversation, finish := newInteractionTestConversation(t, nil)
	defer finish()
	entered := make(chan struct{})
	release := make(chan struct{})
	conversation.handleProviderInteraction(providerInteraction{
		Event: InteractionEvent{ID: "concurrent-1", Choices: []InteractionChoice{{ID: "yes"}}},
		Reply: func(context.Context, InteractionResponse) error {
			close(entered)
			<-release
			return nil
		},
	})

	first := make(chan error, 1)
	go func() {
		first <- conversation.InteractionReply(context.Background(), "concurrent-1", InteractionResponse{ChoiceIDs: []string{"yes"}})
	}()
	<-entered
	second := conversation.InteractionReply(context.Background(), "concurrent-1", InteractionResponse{ChoiceIDs: []string{"yes"}})
	if !errors.Is(second, ErrInteractionCompleted) {
		t.Fatalf("concurrent duplicate error = %v, want ErrInteractionCompleted", second)
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatalf("first reply: %v", err)
	}
}

func TestSuccessfulReplyWinsConversationShutdownRace(t *testing.T) {
	conversation, finish := newInteractionTestConversation(t, nil)
	defer finish()
	entered := make(chan struct{})
	release := make(chan struct{})
	conversation.handleProviderInteraction(providerInteraction{
		Event: InteractionEvent{ID: "shutdown-race-1", Choices: []InteractionChoice{{ID: "yes"}}},
		Reply: func(context.Context, InteractionResponse) error {
			close(entered)
			<-release
			return nil
		},
	})

	replied := make(chan error, 1)
	go func() {
		replied <- conversation.InteractionReply(context.Background(), "shutdown-race-1", InteractionResponse{ChoiceIDs: []string{"yes"}})
	}()
	<-entered
	conversation.stopInteractions()
	close(release)
	if err := <-replied; err != nil {
		t.Fatalf("accepted reply error = %v, want nil", err)
	}
}

func TestGracefulStopMarksCanceledHandlerReplyStopped(t *testing.T) {
	fake := newFakeRunner()
	client, cleanup := newTestClient(
		withProcessRunner(fake),
		WithInteractionHandler(func(context.Context, InteractionEvent) (InteractionResponse, error) {
			return InteractionResponse{Text: "answer"}, nil
		}),
	)
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{Provider: TestEcho})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	providerReplyEntered := make(chan struct{})
	conversation.handleProviderInteraction(providerInteraction{
		Event: InteractionEvent{ID: "stop-handler-reply-1", AllowText: true},
		Reply: func(ctx context.Context, _ InteractionResponse) error {
			close(providerReplyEntered)
			<-ctx.Done()
			return ctx.Err()
		},
	})
	<-providerReplyEntered

	stopDone := make(chan error, 1)
	go func() { stopDone <- conversation.Stop(context.Background(), false) }()
	subprocess.waitForSignal(t, syscall.SIGTERM)

	stream := conversation.Stream(context.Background())
	requireStreamEventType[ConversationEvent](t, stream)
	terminal := requireStreamEventType[InteractionEvent](t, stream)
	subprocess.finish(nil)
	if err := <-stopDone; err != nil {
		t.Fatal(err)
	}
	if terminal.Status != StatusStopped || terminal.Response != nil {
		t.Fatalf("handler reply canceled by Stop = %#v", terminal)
	}
}

func TestGracefulStopSettlesBlockedHandlerReplyAndResumesDelivery(t *testing.T) {
	fake := newFakeRunner()
	client, cleanup := newTestClient(
		withProcessRunner(fake),
		WithInteractionHandler(func(context.Context, InteractionEvent) (InteractionResponse, error) {
			return InteractionResponse{Text: "answer"}, nil
		}),
	)
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{Provider: TestEcho})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	stream := conversation.Stream(context.Background())
	requireStreamEventType[ConversationEvent](t, stream)

	providerReplyEntered := make(chan struct{})
	releaseProviderReply := make(chan struct{})
	conversation.handleProviderInteraction(providerInteraction{
		Event: InteractionEvent{ID: "stop-blocked-handler-reply-1", AllowText: true},
		Reply: func(context.Context, InteractionResponse) error {
			close(providerReplyEntered)
			<-releaseProviderReply
			return nil
		},
	})
	<-providerReplyEntered
	conversation.appendStreamDelta("after-interaction", "after")

	stopDone := make(chan error, 1)
	go func() { stopDone <- conversation.Stop(context.Background(), false) }()
	subprocess.waitForSignal(t, syscall.SIGTERM)

	var first, second StreamEvent
	var deliveryTimedOut bool
	select {
	case first = <-stream:
	case <-time.After(time.Second):
		deliveryTimedOut = true
	}
	if !deliveryTimedOut {
		select {
		case second = <-stream:
		case <-time.After(time.Second):
			deliveryTimedOut = true
		}
	}

	close(releaseProviderReply)
	subprocess.finish(nil)
	if err := <-stopDone; err != nil {
		t.Fatal(err)
	}
	if deliveryTimedOut {
		t.Fatal("Stop did not settle the blocked interaction and resume ordered delivery")
	}
	terminal, ok := first.(InteractionEvent)
	if !ok || terminal.Status != StatusStopped || terminal.Response != nil {
		t.Fatalf("first event after Stop = %#v, want stopped interaction", first)
	}
	text, ok := second.(TextEvent)
	if !ok || text.Delta != "after" {
		t.Fatalf("second event after Stop = %#v, want buffered text", second)
	}
}

func TestGracefulStopMarksCanceledUnattendedReplyStopped(t *testing.T) {
	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{Provider: TestEcho})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	waitDone := make(chan error, 1)
	go func() {
		_, err := conversation.Wait(context.Background())
		waitDone <- err
	}()
	waitForClosedStdin(t, subprocess.stdin)

	providerReplyEntered := make(chan struct{})
	conversation.handleProviderInteraction(providerInteraction{
		Event: InteractionEvent{ID: "stop-unattended-reply-1", AllowText: true},
		Reply: func(ctx context.Context, _ InteractionResponse) error {
			close(providerReplyEntered)
			<-ctx.Done()
			return ctx.Err()
		},
	})
	<-providerReplyEntered

	stopDone := make(chan error, 1)
	go func() { stopDone <- conversation.Stop(context.Background(), false) }()
	subprocess.waitForSignal(t, syscall.SIGTERM)

	stream := conversation.Stream(context.Background())
	requireStreamEventType[ConversationEvent](t, stream)
	terminal := requireStreamEventType[InteractionEvent](t, stream)
	subprocess.finish(nil)
	if err := <-stopDone; err != nil {
		t.Fatal(err)
	}
	if err := <-waitDone; !errors.Is(err, ErrStopped) {
		t.Fatalf("Wait error = %v, want ErrStopped", err)
	}
	if terminal.Status != StatusStopped || terminal.Response != nil {
		t.Fatalf("unattended reply canceled by Stop = %#v", terminal)
	}
}

func TestProviderCancellationStopsPendingInteraction(t *testing.T) {
	conversation, finish := newInteractionTestConversation(t, nil)
	defer finish()
	stream := conversation.Stream(context.Background())
	requireStreamEventType[ConversationEvent](t, stream)
	canceled := make(chan struct{})
	var replies atomic.Int32
	conversation.handleProviderInteraction(providerInteraction{
		Event:    InteractionEvent{ID: "provider-canceled-1", Choices: []InteractionChoice{{ID: "yes"}}},
		Canceled: canceled,
		Reply: func(context.Context, InteractionResponse) error {
			replies.Add(1)
			return nil
		},
	})
	requireStreamEventType[InteractionEvent](t, stream)
	close(canceled)

	deadline := time.Now().Add(time.Second)
	for {
		err := conversation.InteractionReply(context.Background(), "provider-canceled-1", InteractionResponse{ChoiceIDs: []string{"yes"}})
		if errors.Is(err, ErrInteractionUnknown) {
			break
		}
		if err == nil {
			t.Fatal("reply succeeded after provider cancellation")
		}
		if time.Now().After(deadline) {
			t.Fatalf("reply error = %v, want ErrInteractionUnknown", err)
		}
		time.Sleep(time.Millisecond)
	}
	if replies.Load() != 0 {
		t.Fatalf("provider replies = %d, want 0", replies.Load())
	}

	replay := conversation.Stream(context.Background())
	requireStreamEventType[ConversationEvent](t, replay)
	terminal := requireStreamEventType[InteractionEvent](t, replay)
	if terminal.Status != StatusStopped || terminal.Response != nil {
		t.Fatalf("provider-canceled replay = %#v", terminal)
	}
}

func TestProviderCancellationWinsInFlightReplyFailure(t *testing.T) {
	conversation, finish := newInteractionTestConversation(t, nil)
	defer finish()
	canceled := make(chan struct{})
	conversation.handleProviderInteraction(providerInteraction{
		Event:    InteractionEvent{ID: "provider-race-1", Choices: []InteractionChoice{{ID: "yes"}}},
		Canceled: canceled,
		Reply: func(context.Context, InteractionResponse) error {
			close(canceled)
			return errors.New("provider request already resolved")
		},
	})

	err := conversation.InteractionReply(context.Background(), "provider-race-1", InteractionResponse{ChoiceIDs: []string{"yes"}})
	if !errors.Is(err, ErrInteractionUnknown) {
		t.Fatalf("reply error = %v, want ErrInteractionUnknown", err)
	}

	replay := conversation.Stream(context.Background())
	requireStreamEventType[ConversationEvent](t, replay)
	terminal := requireStreamEventType[InteractionEvent](t, replay)
	if terminal.Status != StatusStopped || terminal.Response != nil {
		t.Fatalf("provider-canceled replay = %#v", terminal)
	}
}

func TestAlreadyCanceledProviderInteractionSkipsHandler(t *testing.T) {
	canceled := make(chan struct{})
	close(canceled)
	conversation, finish := newInteractionTestConversation(t, func(context.Context, InteractionEvent) (InteractionResponse, error) {
		t.Fatal("handler called for an already-canceled interaction")
		return InteractionResponse{}, nil
	})
	defer finish()
	conversation.handleProviderInteraction(providerInteraction{
		Event:    InteractionEvent{ID: "already-canceled-1", AllowText: true},
		Canceled: canceled,
		Reply: func(context.Context, InteractionResponse) error {
			t.Fatal("provider reply sent for an already-canceled interaction")
			return nil
		},
	})

	stream := conversation.Stream(context.Background())
	requireStreamEventType[ConversationEvent](t, stream)
	terminal := requireStreamEventType[InteractionEvent](t, stream)
	if terminal.Status != StatusStopped {
		t.Fatalf("already-canceled interaction = %#v", terminal)
	}
}

func TestLateInteractionAfterShutdownIsCanceledAtProvider(t *testing.T) {
	for _, cancelRun := range []bool{false, true} {
		t.Run(map[bool]string{false: "active run context", true: "canceled run context"}[cancelRun], func(t *testing.T) {
			conversation, finish := newInteractionTestConversation(t, nil)
			defer finish()
			conversation.cancelInteractions()
			if cancelRun {
				conversation.runCancel()
			}
			replied := make(chan struct {
				response InteractionResponse
				ctxErr   error
			}, 1)
			conversation.handleProviderInteraction(providerInteraction{
				Event: InteractionEvent{ID: "late-shutdown-1", AllowText: true},
				Reply: func(ctx context.Context, response InteractionResponse) error {
					replied <- struct {
						response InteractionResponse
						ctxErr   error
					}{response: response, ctxErr: ctx.Err()}
					return nil
				},
			})

			select {
			case got := <-replied:
				if got.ctxErr != nil || !reflect.DeepEqual(got.response, InteractionResponse{Cancel: true}) {
					t.Fatalf("provider cancellation = %#v, ctx error = %v", got.response, got.ctxErr)
				}
			case <-time.After(time.Second):
				t.Fatal("late provider interaction was not canceled")
			}

			replay := conversation.Stream(context.Background())
			requireStreamEventType[ConversationEvent](t, replay)
			terminal := requireStreamEventType[InteractionEvent](t, replay)
			if terminal.Status != StatusStopped || terminal.Response != nil {
				t.Fatalf("late shutdown replay = %#v", terminal)
			}
		})
	}
}

func TestInteractionHandlerErrorFailsClosed(t *testing.T) {
	providerReply := make(chan InteractionResponse, 1)
	conversation, finish := newInteractionTestConversation(t, func(context.Context, InteractionEvent) (InteractionResponse, error) {
		return InteractionResponse{Text: "ignored"}, errors.New("handler detail")
	})
	conversation.handleProviderInteraction(providerInteraction{
		Event: InteractionEvent{ID: "handler-error-1", AllowText: true},
		Reply: func(_ context.Context, response InteractionResponse) error {
			providerReply <- response
			return nil
		},
	})
	select {
	case response := <-providerReply:
		if !reflect.DeepEqual(response, InteractionResponse{Cancel: true}) {
			t.Fatalf("fail-closed response = %#v", response)
		}
	case <-time.After(time.Second):
		t.Fatal("handler error did not send fail-closed cancellation")
	}
	finish()

	var got InteractionEvent
	for raw := range conversation.Stream(context.Background()) {
		if event, ok := raw.(InteractionEvent); ok {
			got = event
		}
	}
	if got.ID != "handler-error-1" || got.Status != StatusFailed || got.Response != nil {
		t.Fatalf("failed handler replay = %#v", got)
	}
}

func TestProviderCancellationWinsHandlerReplyFailure(t *testing.T) {
	releaseHandler := make(chan struct{})
	conversation, finish := newInteractionTestConversation(t, func(context.Context, InteractionEvent) (InteractionResponse, error) {
		<-releaseHandler
		return InteractionResponse{Text: "answer"}, nil
	})
	defer finish()
	canceled := make(chan struct{})
	conversation.handleProviderInteraction(providerInteraction{
		Event: InteractionEvent{ID: "handler-provider-race-1", AllowText: true},
		Reply: func(context.Context, InteractionResponse) error {
			close(canceled)
			return errors.New("provider request already resolved")
		},
	})
	conversation.interactionMu.Lock()
	conversation.interactions["handler-provider-race-1"].canceled = canceled
	conversation.interactionMu.Unlock()
	close(releaseHandler)

	waitForInteractionPhase(t, conversation, "handler-provider-race-1", interactionPhaseExpired)
	replay := conversation.Stream(context.Background())
	requireStreamEventType[ConversationEvent](t, replay)
	terminal := requireStreamEventType[InteractionEvent](t, replay)
	if terminal.Status != StatusStopped || terminal.Response != nil {
		t.Fatalf("provider-canceled handler replay = %#v", terminal)
	}
}

func TestConversationShutdownCancelsInteractionHandler(t *testing.T) {
	fake := newFakeRunner()
	entered := make(chan struct{})
	canceled := make(chan struct{})
	client, cleanup := newTestClient(
		withProcessRunner(fake),
		WithInteractionHandler(func(ctx context.Context, _ InteractionEvent) (InteractionResponse, error) {
			close(entered)
			<-ctx.Done()
			close(canceled)
			return InteractionResponse{}, ctx.Err()
		}),
	)
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{Provider: TestEcho})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	conversation.handleProviderInteraction(providerInteraction{
		Event: InteractionEvent{ID: "shutdown-1", AllowText: true},
		Reply: func(context.Context, InteractionResponse) error {
			t.Fatal("shutdown interaction reached provider")
			return nil
		},
	})
	<-entered
	subprocess.finish(nil)
	if _, err := conversation.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("conversation shutdown did not cancel interaction handler")
	}

	var interactions []InteractionEvent
	for raw := range conversation.Stream(context.Background()) {
		if event, ok := raw.(InteractionEvent); ok {
			interactions = append(interactions, event)
		}
	}
	if len(interactions) != 1 || interactions[0].ID != "shutdown-1" || interactions[0].Status != StatusStopped {
		t.Fatalf("shutdown interactions = %#v", interactions)
	}
}

func TestWaitCancelsUnownedInteraction(t *testing.T) {
	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{Provider: TestEcho})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	waitDone := make(chan error, 1)
	go func() {
		_, err := conversation.Wait(context.Background())
		waitDone <- err
	}()
	waitForClosedStdin(t, subprocess.stdin)

	replied := make(chan InteractionResponse, 1)
	conversation.handleProviderInteraction(providerInteraction{
		Event: InteractionEvent{ID: "unattended-1", AllowText: true},
		Reply: func(_ context.Context, response InteractionResponse) error {
			replied <- response
			return nil
		},
	})
	select {
	case got := <-replied:
		if !got.Cancel {
			t.Fatalf("unattended response = %#v, want cancellation", got)
		}
	case <-time.After(time.Second):
		t.Fatal("Wait did not cancel unattended interaction")
	}

	subprocess.finish(nil)
	if err := <-waitDone; err != nil {
		t.Fatal(err)
	}
	var got InteractionEvent
	for event := range conversation.Stream(context.Background()) {
		if interaction, ok := event.(InteractionEvent); ok {
			got = interaction
		}
	}
	if got.ID != "unattended-1" || got.Status != StatusStopped {
		t.Fatalf("unattended replay = %#v", got)
	}
}

func TestCanceledWaitStillSendsUnattendedCancellation(t *testing.T) {
	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{Provider: TestEcho})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)

	replied := make(chan struct {
		response InteractionResponse
		err      error
	}, 1)
	conversation.handleProviderInteraction(providerInteraction{
		Event: InteractionEvent{ID: "canceled-wait-1", AllowText: true},
		Reply: func(ctx context.Context, response InteractionResponse) error {
			replied <- struct {
				response InteractionResponse
				err      error
			}{response: response, err: ctx.Err()}
			return ctx.Err()
		},
	})

	waitCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := conversation.Wait(waitCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Wait error = %v, want context.Canceled", err)
	}
	got := <-replied
	if got.err != nil || !got.response.Cancel {
		t.Fatalf("provider cancellation = %#v, context error = %v", got.response, got.err)
	}

	subprocess.finish(nil)
	if _, err := conversation.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestWaitContextCancelsWhileUnattendedReplyIsBlocked(t *testing.T) {
	conversation, finish := newInteractionTestConversation(t, nil)
	release := make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
		finish()
	}()
	entered := make(chan struct{})
	conversation.handleProviderInteraction(providerInteraction{
		Event: InteractionEvent{ID: "blocked-wait-1", AllowText: true},
		Reply: func(context.Context, InteractionResponse) error {
			close(entered)
			<-release
			return nil
		},
	})

	waitCtx, cancel := context.WithCancel(context.Background())
	waitDone := make(chan error, 1)
	go func() {
		_, err := conversation.Wait(waitCtx)
		waitDone <- err
	}()
	<-entered
	cancel()
	select {
	case err := <-waitDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Wait error = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Wait remained blocked in unattended interaction reply")
	}
	close(release)
}

func TestWaitSkipsProviderReplyForExpiredInteraction(t *testing.T) {
	conversation, finish := newInteractionTestConversation(t, nil)
	defer finish()
	var replies atomic.Int32
	conversation.handleProviderInteraction(providerInteraction{
		Event: InteractionEvent{ID: "expired-wait-1", AllowText: true},
		Reply: func(context.Context, InteractionResponse) error {
			replies.Add(1)
			return errors.New("provider request already expired")
		},
	})
	canceled := make(chan struct{})
	conversation.interactionMu.Lock()
	conversation.interactions["expired-wait-1"].canceled = canceled
	conversation.interactionMu.Unlock()
	close(canceled)

	waitCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := conversation.Wait(waitCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Wait error = %v, want context.Canceled", err)
	}

	waitForInteractionPhase(t, conversation, "expired-wait-1", interactionPhaseExpired)
	if replies.Load() != 0 {
		t.Fatalf("provider replies = %d, want 0", replies.Load())
	}

	replay := conversation.Stream(context.Background())
	requireStreamEventType[ConversationEvent](t, replay)
	terminal := requireStreamEventType[InteractionEvent](t, replay)
	if terminal.Status != StatusStopped || terminal.Response != nil {
		t.Fatalf("expired replay = %#v", terminal)
	}
}

func TestProviderCancellationWinsUnattendedReplyFailure(t *testing.T) {
	conversation, finish := newInteractionTestConversation(t, nil)
	defer finish()
	canceled := make(chan struct{})
	conversation.handleProviderInteraction(providerInteraction{
		Event: InteractionEvent{ID: "wait-provider-race-1", AllowText: true},
		Reply: func(context.Context, InteractionResponse) error {
			close(canceled)
			return errors.New("provider request already resolved")
		},
	})
	conversation.interactionMu.Lock()
	conversation.interactions["wait-provider-race-1"].canceled = canceled
	conversation.interactionMu.Unlock()

	waitCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := conversation.Wait(waitCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Wait error = %v, want context.Canceled", err)
	}
	waitForInteractionPhase(t, conversation, "wait-provider-race-1", interactionPhaseExpired)

	replay := conversation.Stream(context.Background())
	requireStreamEventType[ConversationEvent](t, replay)
	terminal := requireStreamEventType[InteractionEvent](t, replay)
	if terminal.Status != StatusStopped || terminal.Response != nil {
		t.Fatalf("provider-canceled Wait replay = %#v", terminal)
	}
}

func TestStopCancelsInteractionHandlerBeforeProcessExit(t *testing.T) {
	entered := make(chan struct{})
	canceled := make(chan struct{})
	fake := newFakeRunner()
	client, cleanup := newTestClient(
		withProcessRunner(fake),
		WithInteractionHandler(func(ctx context.Context, _ InteractionEvent) (InteractionResponse, error) {
			close(entered)
			<-ctx.Done()
			close(canceled)
			return InteractionResponse{}, ctx.Err()
		}),
	)
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{Provider: TestEcho})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	conversation.handleProviderInteraction(providerInteraction{
		Event: InteractionEvent{ID: "stop-handler-1", AllowText: true},
		Reply: func(context.Context, InteractionResponse) error {
			t.Fatal("stopped handler reached provider")
			return nil
		},
	})
	<-entered

	stopDone := make(chan error, 1)
	go func() { stopDone <- conversation.Stop(context.Background(), false) }()
	subprocess.waitForSignal(t, syscall.SIGTERM)
	select {
	case <-canceled:
	case <-time.After(time.Second):
		subprocess.finish(nil)
		<-stopDone
		t.Fatal("interaction handler remained active after Stop began")
	}

	subprocess.finish(nil)
	if err := <-stopDone; err != nil {
		t.Fatal(err)
	}
}

func newInteractionTestConversation(t *testing.T, handler InteractionHandler) (*Conversation, func()) {
	t.Helper()
	fake := newFakeRunner()
	options := []Option{withProcessRunner(fake)}
	if handler != nil {
		options = append(options, WithInteractionHandler(handler))
	}
	client, cleanup := newTestClient(options...)
	conversation, err := client.Start(context.Background(), Request{Provider: TestEcho})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	return conversation, func() {
		subprocess.finish(nil)
		_, _ = conversation.Wait(context.Background())
		_ = cleanup()
	}
}

func requireStreamEventType[T StreamEvent](t *testing.T, stream <-chan StreamEvent) T {
	t.Helper()
	select {
	case raw := <-stream:
		event, ok := raw.(T)
		if !ok {
			t.Fatalf("stream event = %T, want %T", raw, *new(T))
		}
		return event
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for %T", *new(T))
	}
	return *new(T)
}

func waitForInteractionPhase(t *testing.T, conversation *Conversation, id string, want interactionPhase) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for {
		conversation.interactionMu.Lock()
		phase := conversation.interactions[id].phase
		conversation.interactionMu.Unlock()
		if phase == want {
			return
		}
		if phase == interactionPhaseTerminal || phase == interactionPhaseExpired || time.Now().After(deadline) {
			t.Fatalf("interaction phase = %v, want %v", phase, want)
		}
		time.Sleep(time.Millisecond)
	}
}

func containsInteractionSecret(event InteractionEvent, secret string) bool {
	if event.Response == nil {
		return false
	}
	return containsString(event.Response.Text, secret) || containsString(joinStrings(event.Response.ChoiceIDs), secret)
}

func containsString(value, substring string) bool {
	return len(substring) > 0 && len(value) >= len(substring) && stringContains(value, substring)
}

func joinStrings(values []string) string {
	var joined string
	for _, value := range values {
		joined += value
	}
	return joined
}

func stringContains(value, substring string) bool {
	for i := 0; i+len(substring) <= len(value); i++ {
		if value[i:i+len(substring)] == substring {
			return true
		}
	}
	return false
}
