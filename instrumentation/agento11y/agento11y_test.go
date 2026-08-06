package agento11y

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/grafana/a3"
	sdk "github.com/grafana/agento11y/go/agento11y"
	"go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestHookUsesOwnedClientIdentityAndTags(t *testing.T) {
	spans := tracetest.NewSpanRecorder()
	provider := trace.NewTracerProvider(trace.WithSpanProcessor(spans))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	client := sdk.NewClient(sdk.Config{
		Tracer:           provider.Tracer("a3-test"),
		GenerationExport: sdk.GenerationExportConfig{Protocol: sdk.GenerationExportProtocolNone},
		AgentName:        "a3-reviewer",
		Tags:             map[string]string{"service": "a3", "environment": "test"},
	})
	t.Cleanup(func() { _ = client.Shutdown(context.Background()) })

	hook, err := New(client)
	if err != nil {
		t.Fatal(err)
	}

	startedAt := time.Date(2026, 8, 5, 12, 0, 0, 0, time.UTC)
	ctx := hook(context.Background(), a3.LifecycleEvent{
		Kind: a3.LifecycleStarted,
		Started: a3.ConversationInfo{
			ID:        "conversation-1",
			Provider:  a3.Codex,
			ModelName: "gpt-5",
			Prompt:    "private prompt",
			Tags: map[string]string{
				"service": "request-service",
				"repo":    "a3",
			},
			StartedAt: startedAt,
		},
	})
	hook(ctx, a3.LifecycleEvent{
		Kind: a3.LifecycleFinished,
		Finished: a3.Result{
			ID:         "conversation-1",
			Provider:   a3.Codex,
			Message:    "private answer",
			Output:     "private stdout",
			Stderr:     "private stderr",
			ExitCode:   0,
			ExitOK:     true,
			FinishedAt: startedAt.Add(time.Second),
		},
	})
	if err := client.Flush(context.Background()); err != nil {
		t.Fatalf("Flush after conversation = %v; hook must not shut down the caller-owned client", err)
	}

	ended := spans.Ended()
	if len(ended) != 1 {
		t.Fatalf("ended spans = %d, want 1", len(ended))
	}
	attrs := attributeMap(ended[0])
	for key, want := range map[string]string{
		"gen_ai.agent.name":         "a3-reviewer",
		"gen_ai.provider.name":      "codex",
		"gen_ai.request.model":      "gpt-5",
		"agento11y.tag.service":     "request-service",
		"agento11y.tag.environment": "test",
		"agento11y.tag.repo":        "a3",
	} {
		if got := attrs[key]; got != want {
			t.Errorf("attribute %q = %q, want %q", key, got, want)
		}
	}
	for _, secret := range []string{"private prompt", "private answer", "private stdout", "private stderr"} {
		for key, value := range attrs {
			if value == secret {
				t.Errorf("attribute %q leaked private content", key)
			}
		}
	}
}

func TestNewRejectsNilClient(t *testing.T) {
	hook, err := New(nil)
	if hook != nil {
		t.Fatal("New(nil) returned a hook")
	}
	if !errors.Is(err, ErrNilClient) {
		t.Fatalf("New(nil) error = %v, want ErrNilClient", err)
	}
}

func TestStopReasonAcceptsExpectedProviderShutdown(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name   string
		result a3.Result
		want   string
	}{
		{name: "expected nonzero shutdown", result: a3.Result{ExitCode: 255, ExitOK: true}, want: "completed"},
		{name: "unexpected zero exit", result: a3.Result{ExitCode: 0, ExitOK: false}, want: "failed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := stopReason(test.result); got != test.want {
				t.Fatalf("stop reason = %q, want %q", got, test.want)
			}
		})
	}
}

func attributeMap(span trace.ReadOnlySpan) map[string]string {
	attrs := make(map[string]string)
	for _, attr := range span.Attributes() {
		attrs[string(attr.Key)] = attr.Value.AsString()
	}
	return attrs
}
