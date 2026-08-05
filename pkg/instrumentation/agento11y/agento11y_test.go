package agento11y

import (
	"context"
	"testing"
	"time"

	"github.com/grafana/a3"
	sdk "github.com/grafana/agento11y/go/agento11y"
	"go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestHookRecordsOneSafeConversationOperation(t *testing.T) {
	spans := tracetest.NewSpanRecorder()
	provider := trace.NewTracerProvider(trace.WithSpanProcessor(spans))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	client := sdk.NewClient(sdk.Config{
		Tracer:           provider.Tracer("a3-test"),
		GenerationExport: sdk.GenerationExportConfig{Protocol: sdk.GenerationExportProtocolNone},
	})
	t.Cleanup(func() { _ = client.Shutdown(context.Background()) })

	defaults := map[string]string{"service": "a3", "environment": "test"}
	hook := New(Config{Client: client, Tags: defaults})
	defaults["service"] = "mutated"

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
			FinishedAt: startedAt.Add(time.Second),
		},
	})

	ended := spans.Ended()
	if len(ended) != 1 {
		t.Fatalf("ended spans = %d, want 1", len(ended))
	}
	attrs := attributeMap(ended[0])
	for key, want := range map[string]string{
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

func TestMergeTagsRequestWinsAndReturnsSnapshot(t *testing.T) {
	defaults := map[string]string{"same": "default", "default": "one"}
	request := map[string]string{"same": "request", "request": "two"}
	got := mergeTags(defaults, request)
	defaults["default"] = "changed"
	request["request"] = "changed"
	if want := map[string]string{"same": "request", "default": "one", "request": "two"}; !mapsEqual(got, want) {
		t.Fatalf("mergeTags() = %#v, want %#v", got, want)
	}
}

func attributeMap(span trace.ReadOnlySpan) map[string]string {
	attrs := make(map[string]string)
	for _, attr := range span.Attributes() {
		attrs[string(attr.Key)] = attr.Value.AsString()
	}
	return attrs
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if b[key] != value {
			return false
		}
	}
	return true
}
