// Test overview:
//
// System under test: the net/http handler that prepares and serves a3 chats.
// These tests cover request decoding, lifecycle callbacks, safe HTTP failures,
// and detailed completion errors.

package aiui

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/grafana/a3"
)

func TestHandlerDecodesAndServesChat(t *testing.T) {
	t.Parallel()

	client := a3.New()
	defer client.Close()
	finished := make(chan a3.Result, 1)
	handler := NewHandler(client, func(_ *http.Request, message Message) (Chat, error) {
		if message.ChatID() != "chat-1" || message.UserText() != "hello" {
			t.Fatalf("message = chat %q text %q", message.ChatID(), message.UserText())
		}
		return Chat{
			Request: a3.Request{
				Provider:    a3.TestEcho,
				CommandPath: testEchoBinary(t),
				ExtraArgs:   []string{"slow"},
			},
			Options: ChatOptions{MessageID: "assistant-1", TextPartID: "text-1"},
			Finished: func(result a3.Result, err error) {
				if err != nil {
					t.Errorf("Finished error = %v", err)
				}
				finished <- result
			},
		}, nil
	})

	request := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(`{
		"id":"chat-1",
		"trigger":"submit-message",
		"messageId":"user-1",
		"messages":[{"id":"user-1","role":"user","parts":[{"type":"text","text":"hello"}]}]
	}`))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if got := response.Header().Get("x-vercel-ai-ui-message-stream"); got != "v1" {
		t.Fatalf("protocol header = %q", got)
	}
	if result := <-finished; result.Message != "slow-1\nslow-2\nslow-3\n" {
		t.Fatalf("Finished result.Message = %q", result.Message)
	}
	if !containsString(sseData(response.Body.String()), `{"type":"finish","finishReason":"stop"}`) {
		t.Fatalf("response does not contain finish: %s", response.Body.String())
	}
}

func TestHandlerReturnsHTTPErrorBeforeStreaming(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		method  string
		body    string
		prepare func(*http.Request, Message) (Chat, error)
		status  int
	}{
		{name: "method", method: http.MethodGet, status: http.StatusMethodNotAllowed},
		{name: "invalid message", method: http.MethodPost, body: `{}`, status: http.StatusBadRequest},
		{
			name:   "prepare error",
			method: http.MethodPost,
			body:   `{"id":"chat","messages":[{"id":"user","role":"user","parts":[{"type":"text","text":"hello"}]}]}`,
			prepare: func(*http.Request, Message) (Chat, error) {
				return Chat{}, errors.New("secret backend detail")
			},
			status: http.StatusInternalServerError,
		},
		{
			name:   "invalid chat options",
			method: http.MethodPost,
			body:   `{"id":"chat","messages":[{"id":"user","role":"user","parts":[{"type":"text","text":"hello"}]}]}`,
			prepare: func(*http.Request, Message) (Chat, error) {
				return Chat{Options: ChatOptions{MessageMetadata: func() {}}}, nil
			},
			status: http.StatusInternalServerError,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			handler := NewHandler(nil, tt.prepare)
			request := httptest.NewRequest(tt.method, "/api/chat", strings.NewReader(tt.body))
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != tt.status {
				t.Fatalf("status = %d, want %d", response.Code, tt.status)
			}
			if strings.Contains(response.Body.String(), "secret backend detail") {
				t.Fatalf("response leaked prepare error: %q", response.Body.String())
			}
		})
	}
}

func TestHandlerFinishedReceivesServeError(t *testing.T) {
	t.Parallel()

	client := a3.New()
	defer client.Close()
	finished := make(chan error, 1)
	handler := NewHandler(client, func(*http.Request, Message) (Chat, error) {
		return Chat{
			Request: a3.Request{Provider: a3.Provider("missing")},
			Finished: func(_ a3.Result, err error) {
				finished <- err
			},
		}, nil
	})
	request := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(
		`{"id":"chat","messages":[{"id":"user","role":"user","parts":[{"type":"text","text":"hello"}]}]}`,
	))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	select {
	case err := <-finished:
		if !errors.Is(err, a3.ErrUnknownProvider) {
			t.Fatalf("Finished error = %v, want ErrUnknownProvider", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Finished was not called")
	}
}

func TestHandlerRejectsRelayBeforeStreaming(t *testing.T) {
	t.Parallel()

	finished := make(chan error, 1)
	client := a3.New()
	defer client.Close()
	handler := NewHandler(client, func(*http.Request, Message) (Chat, error) {
		return Chat{
			Request: a3.Request{Provider: a3.Codex, Interactions: a3.InteractionRelay},
			Finished: func(_ a3.Result, err error) {
				finished <- err
			},
		}, nil
	})
	request := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(
		`{"id":"chat","messages":[{"id":"user","role":"user","parts":[{"type":"text","text":"hello"}]}]}`,
	))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusInternalServerError)
	}
	if got := response.Header().Get("Content-Type"); got == "text/event-stream" {
		t.Fatalf("relay rejection opened SSE with Content-Type %q", got)
	}
	select {
	case err := <-finished:
		if !errors.Is(err, a3.ErrInteractionUnsupported) {
			t.Fatalf("Finished error = %v, want ErrInteractionUnsupported", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Finished was not called")
	}
}

func TestHandlerRejectsSessionContinuation(t *testing.T) {
	t.Parallel()

	prepared := false
	handler := NewHandler(nil, func(*http.Request, Message) (Chat, error) {
		prepared = true
		return Chat{}, nil
	})
	request := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(`{
		"id":"chat","trigger":"submit-message",
		"messages":[
			{"id":"user-1","role":"user","parts":[{"type":"text","text":"hello"}]},
			{"id":"assistant-1","role":"assistant","parts":[{
				"type":"dynamic-tool","toolName":"a3_interaction","toolCallId":"interaction-1",
				"state":"output-available","input":{},"output":{}
			}]}
		]
	}`))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusBadRequest)
	}
	if prepared {
		t.Fatal("session continuation reached one-shot Prepare")
	}
}

func TestHandlerRejectsNamespacedInteractionResponse(t *testing.T) {
	t.Parallel()

	prepared := false
	handler := NewHandler(nil, func(*http.Request, Message) (Chat, error) {
		prepared = true
		return Chat{}, nil
	})
	request := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(`{
		"id":"chat","trigger":"submit-message",
		"messages":[{"id":"user-1","role":"user","parts":[{"type":"text","text":"hello"}]}],
		"a3":{"interactionResponse":{"interactionId":"interaction-1","cancel":true}}
	}`))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusBadRequest)
	}
	if prepared {
		t.Fatal("namespaced interaction response reached one-shot Prepare")
	}
}
