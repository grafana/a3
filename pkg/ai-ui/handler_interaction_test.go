// Test overview:
//
// System under test: the authenticated HTTP bridge for replies to live a3
// interactions. These tests protect authorization ordering, error mapping,
// one-shot forwarding, and response secrecy.

package aiui

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/grafana/a3"
)

func TestInteractionRepliesAuthorizesBeforeConversationLookup(t *testing.T) {
	t.Parallel()

	handler := NewHandler(nil, nil)
	replier := &recordingInteractionReplier{}
	release := handler.trackConversation("conversation-1", replier)
	defer release()

	authorized := false
	endpoint := handler.InteractionReplies(func(_ *http.Request, conversationID string) error {
		authorized = true
		if conversationID != "conversation-1" {
			t.Fatalf("conversation ID = %q", conversationID)
		}
		return errors.New("not this caller's conversation")
	})
	request := httptest.NewRequest(http.MethodPost, "/api/interactions/reply", strings.NewReader(`{
		"conversationId":"conversation-1",
		"interactionId":"permission-1",
		"response":{"choiceIds":["allow"]}
	}`))
	response := httptest.NewRecorder()
	endpoint.ServeHTTP(response, request)

	if !authorized {
		t.Fatal("authorizer was not called")
	}
	if response.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusForbidden)
	}
	if got := replier.calls(); len(got) != 0 {
		t.Fatalf("replies = %#v, want none", got)
	}
	if strings.Contains(response.Body.String(), "not this caller") || strings.Contains(response.Body.String(), "allow") {
		t.Fatalf("response leaked private detail: %q", response.Body.String())
	}
}

func TestInteractionRepliesForwardsAuthorizedResponse(t *testing.T) {
	t.Parallel()

	handler := NewHandler(nil, nil)
	replier := &recordingInteractionReplier{}
	release := handler.trackConversation("conversation-1", replier)
	defer release()
	endpoint := handler.InteractionReplies(func(*http.Request, string) error { return nil })
	request := httptest.NewRequest(http.MethodPost, "/api/interactions/reply", strings.NewReader(`{
		"conversationId":"conversation-1",
		"interactionId":"question-1",
		"response":{"choiceIds":["one","two"],"text":"private answer","cancel":false}
	}`))
	response := httptest.NewRecorder()
	endpoint.ServeHTTP(response, request)

	if response.Code != http.StatusNoContent {
		t.Fatalf("status = %d body = %q, want 204", response.Code, response.Body.String())
	}
	want := interactionReplyCall{
		id:       "question-1",
		response: a3.InteractionResponse{ChoiceIDs: []string{"one", "two"}, Text: "private answer"},
	}
	if got := replier.calls(); len(got) != 1 || !reflectInteractionReply(got[0], want) {
		t.Fatalf("replies = %#v, want %#v", got, want)
	}
}

func TestInteractionRepliesMapsSafeHTTPFailures(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		err    error
		status int
	}{
		{name: "invalid", err: fmtInteractionError(a3.ErrInteractionInvalid, "secret answer"), status: http.StatusBadRequest},
		{name: "unknown", err: fmtInteractionError(a3.ErrInteractionUnknown, "provider payload"), status: http.StatusNotFound},
		{name: "completed", err: fmtInteractionError(a3.ErrInteractionCompleted, "prior reply"), status: http.StatusConflict},
		{name: "transport", err: fmtInteractionError(a3.ErrInteractionTransport, "token abc123"), status: http.StatusBadGateway},
		{name: "other", err: errors.New("private failure"), status: http.StatusInternalServerError},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			handler := NewHandler(nil, nil)
			replier := &recordingInteractionReplier{err: test.err}
			release := handler.trackConversation("conversation-1", replier)
			defer release()
			endpoint := handler.InteractionReplies(func(*http.Request, string) error { return nil })
			request := httptest.NewRequest(http.MethodPost, "/api/interactions/reply", strings.NewReader(`{
				"conversationId":"conversation-1","interactionId":"interaction-1",
				"response":{"text":"secret answer"}
			}`))
			response := httptest.NewRecorder()
			endpoint.ServeHTTP(response, request)

			if response.Code != test.status {
				t.Fatalf("status = %d body = %q, want %d", response.Code, response.Body.String(), test.status)
			}
			for _, private := range []string{"secret answer", "provider payload", "prior reply", "abc123", "private failure"} {
				if strings.Contains(response.Body.String(), private) {
					t.Fatalf("response leaked %q: %q", private, response.Body.String())
				}
			}
		})
	}
}

func TestInteractionRepliesRejectsUnsafeRequests(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		method    string
		body      string
		authorize InteractionReplyAuthorizer
		status    int
	}{
		{name: "method", method: http.MethodGet, status: http.StatusMethodNotAllowed},
		{name: "missing authorizer", method: http.MethodPost, body: `{}`, status: http.StatusForbidden},
		{name: "malformed", method: http.MethodPost, body: `{`, authorize: func(*http.Request, string) error { return nil }, status: http.StatusBadRequest},
		{name: "missing IDs", method: http.MethodPost, body: `{"response":{}}`, authorize: func(*http.Request, string) error { return nil }, status: http.StatusBadRequest},
		{name: "expired conversation", method: http.MethodPost, body: `{"conversationId":"gone","interactionId":"gone","response":{}}`, authorize: func(*http.Request, string) error { return nil }, status: http.StatusNotFound},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			handler := NewHandler(nil, nil)
			request := httptest.NewRequest(test.method, "/api/interactions/reply", strings.NewReader(test.body))
			response := httptest.NewRecorder()
			handler.InteractionReplies(test.authorize).ServeHTTP(response, request)
			if response.Code != test.status {
				t.Fatalf("status = %d body = %q, want %d", response.Code, response.Body.String(), test.status)
			}
		})
	}
}

func TestInteractionReplyRegistrationReleaseDoesNotRemoveReplacement(t *testing.T) {
	t.Parallel()

	handler := NewHandler(nil, nil)
	first := &recordingInteractionReplier{}
	second := &recordingInteractionReplier{}
	releaseFirst := handler.trackConversation("conversation-1", first)
	releaseSecond := handler.trackConversation("conversation-1", second)

	releaseFirst()
	if got := handler.conversation("conversation-1"); got != second {
		t.Fatalf("conversation = %#v, want replacement", got)
	}
	releaseSecond()
	if got := handler.conversation("conversation-1"); got != nil {
		t.Fatalf("conversation = %#v, want released", got)
	}
}

type interactionReplyCall struct {
	id       string
	response a3.InteractionResponse
}

type recordingInteractionReplier struct {
	mu      sync.Mutex
	replies []interactionReplyCall
	err     error
}

func (r *recordingInteractionReplier) InteractionReply(_ context.Context, id string, response a3.InteractionResponse) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.replies = append(r.replies, interactionReplyCall{id: id, response: response})
	return r.err
}

func (r *recordingInteractionReplier) calls() []interactionReplyCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]interactionReplyCall(nil), r.replies...)
}

func reflectInteractionReply(got, want interactionReplyCall) bool {
	if got.id != want.id || got.response.Text != want.response.Text || got.response.Cancel != want.response.Cancel {
		return false
	}
	if len(got.response.ChoiceIDs) != len(want.response.ChoiceIDs) {
		return false
	}
	for index := range got.response.ChoiceIDs {
		if got.response.ChoiceIDs[index] != want.response.ChoiceIDs[index] {
			return false
		}
	}
	return true
}

func fmtInteractionError(sentinel error, detail string) error {
	return errors.Join(sentinel, errors.New(detail))
}
