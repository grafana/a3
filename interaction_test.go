package a3

import (
	"context"
	"errors"
	"reflect"
	"sync/atomic"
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
