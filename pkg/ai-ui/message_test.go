// Test overview:
//
// System under test: Vercel DefaultChatTransport request decoding.
// These tests cover supported text messages, caller IDs and metadata, and
// clear validation failures for unsupported UIMessage input.

package aiui

import (
	"errors"
	"strings"
	"testing"
)

func TestDecodeMessageReadsDefaultChatTransportRequest(t *testing.T) {
	t.Parallel()

	request, err := DecodeMessage(strings.NewReader(`{
		"id":"chat-123",
		"trigger":"submit-message",
		"messageId":"trigger-2",
		"messages":[
			{"id":"user-1","role":"user","parts":[{"type":"text","text":"Earlier"}]},
			{"id":"assistant-1","role":"assistant","parts":[{"type":"step-start"},{"type":"text","text":"Reply"}]},
			{"id":"user-2","role":"user","metadata":{"source":"demo"},"parts":[
				{"type":"text","text":"Hello"},
				{"type":"text","text":"world"}
			]}
		]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if request.ChatID() != "chat-123" || request.Trigger() != "submit-message" || request.ID() != "trigger-2" {
		t.Fatalf("request metadata = chat %q trigger %q message %q", request.ChatID(), request.Trigger(), request.ID())
	}
	if got := request.UserText(); got != "Hello\nworld" {
		t.Fatalf("UserText() = %q", got)
	}
	if got := string(request.UserMetadata()); got != `{"source":"demo"}` {
		t.Fatalf("UserMetadata() = %s", got)
	}
}

func TestDecodeMessageRejectsUnsupportedInput(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		body string
		want string
	}{
		{name: "missing chat id", body: `{"messages":[{"id":"1","role":"user","parts":[{"type":"text","text":"x"}]}]}`, want: "request has no chat id"},
		{name: "unknown role", body: `{"id":"chat","messages":[{"id":"1","role":"tool","parts":[{"type":"text","text":"x"}]}]}`, want: `message 0: unsupported role "tool"`},
		{name: "user file", body: `{"id":"chat","messages":[{"id":"1","role":"user","parts":[{"type":"file","url":"x"}]}]}`, want: `message 0 part 0: unsupported user part "file"`},
		{name: "assistant tool", body: `{"id":"chat","messages":[{"id":"1","role":"assistant","parts":[{"type":"tool-shell"}]}]}`, want: `message 0 part 0: unsupported assistant part "tool-shell"`},
		{name: "no user text", body: `{"id":"chat","messages":[{"id":"1","role":"assistant","parts":[{"type":"text","text":"x"}]}]}`, want: "request has no user text"},
		{name: "trailing JSON", body: `{"messages":[]} {}`, want: "decode chat request: unexpected trailing JSON"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := DecodeMessage(strings.NewReader(tt.body))
			if !errors.Is(err, ErrInvalidMessage) {
				t.Fatalf("err = %v, want ErrInvalidMessage", err)
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want text %q", err, tt.want)
			}
		})
	}
}
