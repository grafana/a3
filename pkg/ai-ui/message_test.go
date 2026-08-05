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
		{name: "continuation without history", body: `{"id":"chat","messages":[{"id":"assistant-1","role":"assistant","parts":[{"type":"dynamic-tool","toolName":"a3_interaction","toolCallId":"interaction-1","state":"output-available","input":{},"output":{}}]}]}`, want: "request has no user text"},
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

func TestDecodeMessageAcceptsAISDKInteractionContinuations(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		body string
	}{
		{
			name: "approval response",
			body: `{
				"id":"chat-123",
				"trigger":"submit-message",
				"messageId":"assistant-1",
				"messages":[
					{"id":"user-1","role":"user","parts":[{"type":"text","text":"Run the tests"}]},
					{"id":"assistant-1","role":"assistant","parts":[{
						"type":"dynamic-tool",
						"toolName":"a3_interaction",
						"toolCallId":"interaction-1",
						"state":"approval-responded",
						"input":{"kind":"permission"},
						"approval":{"id":"interaction-1-approval","approved":true}
					}]}
				]
			}`,
		},
		{
			name: "dynamic tool output",
			body: `{
				"id":"chat-123",
				"trigger":"submit-message",
				"messageId":"assistant-1",
				"messages":[
					{"id":"user-1","role":"user","parts":[{"type":"text","text":"Configure deployment"}]},
					{"id":"assistant-1","role":"assistant","parts":[{
						"type":"dynamic-tool",
						"toolName":"a3_interaction",
						"toolCallId":"interaction-2",
						"state":"output-available",
						"input":{"kind":"form"},
						"output":{"answers":[{"questionId":"question-1","values":["production"]}]}
					}]}
				]
			}`,
		},
		{
			name: "redacted secret output with namespaced response",
			body: `{
				"id":"chat-123",
				"trigger":"submit-message",
				"messageId":"assistant-1",
				"messages":[
					{"id":"user-1","role":"user","parts":[{"type":"text","text":"Authenticate"}]},
					{"id":"assistant-1","role":"assistant","parts":[{
						"type":"dynamic-tool",
						"toolName":"a3_interaction",
						"toolCallId":"interaction-3",
						"state":"output-available",
						"input":{"kind":"form"},
						"output":{"redacted":true}
					}]}
				],
				"a3":{"interactionResponse":{"interactionId":"interaction-3","answers":[{"questionId":"question-secret","values":["s3cr3t"]}]}}
			}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			message, err := DecodeMessage(strings.NewReader(tt.body))
			if err != nil {
				t.Fatal(err)
			}
			if message.ID() != "assistant-1" {
				t.Fatalf("ID() = %q, want assistant-1", message.ID())
			}
		})
	}
}

func TestDecodeMessageRejectsMalformedAISDKInteractionParts(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		part string
	}{
		{name: "missing tool name", part: `{"type":"dynamic-tool","toolCallId":"interaction-1","state":"output-available","input":{},"output":{}}`},
		{name: "missing tool call id", part: `{"type":"dynamic-tool","toolName":"a3_interaction","state":"output-available","input":{},"output":{}}`},
		{name: "unsupported state", part: `{"type":"dynamic-tool","toolName":"a3_interaction","toolCallId":"interaction-1","state":"invented","input":{}}`},
		{name: "approval without id", part: `{"type":"dynamic-tool","toolName":"a3_interaction","toolCallId":"interaction-1","state":"approval-responded","input":{},"approval":{"approved":true}}`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			body := `{"id":"chat","messageId":"assistant-1","messages":[` +
				`{"id":"user-1","role":"user","parts":[{"type":"text","text":"hello"}]},` +
				`{"id":"assistant-1","role":"assistant","parts":[` + tt.part + `]}]}`
			_, err := DecodeMessage(strings.NewReader(body))
			if !errors.Is(err, ErrInvalidMessage) {
				t.Fatalf("err = %v, want ErrInvalidMessage", err)
			}
		})
	}
}

func TestDecodeMessageRejectsUnknownA3InteractionResponseFields(t *testing.T) {
	t.Parallel()

	_, err := DecodeMessage(strings.NewReader(`{
		"id":"chat","messages":[{"id":"user-1","role":"user","parts":[{"type":"text","text":"hello"}]}],
		"a3":{"interactionResponse":{"interactionId":"interaction-1","answers":[],"unexpected":"value"}}
	}`))
	if !errors.Is(err, ErrInvalidMessage) {
		t.Fatalf("err = %v, want ErrInvalidMessage", err)
	}
}
