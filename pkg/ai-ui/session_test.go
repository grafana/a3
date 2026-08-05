// Test overview:
//
// System under test: application-owned AI SDK sessions. These tests cover
// replay cursors, interaction pause/resume, exact continuation validation,
// secret redaction, stable message IDs, completion ownership, and Stop.

package aiui

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/grafana/a3"
)

func TestSessionPausesForBinaryApprovalAndResumesSameMessage(t *testing.T) {
	t.Parallel()

	interaction := binaryApprovalInteraction("interaction-1")
	conversation := newFakeSessionConversation(
		a3.ConversationEvent{
			ID: "conversation-1", Provider: a3.Codex, State: a3.ConversationStateRunning,
			Capabilities: a3.Capabilities{Interactions: true}, ExitCode: -1,
		},
		a3.TextEvent{ID: "assistant", Delta: "I need approval.\n"},
		interaction,
	)
	conversation.onRespond = func(response a3.InteractionResponse) {
		conversation.finish(
			a3.InteractionEvent{
				ID: interaction.ID, Provider: interaction.Provider, Kind: interaction.Kind,
				State: a3.InteractionStateResolved, Title: interaction.Title,
				Message: interaction.Message, Decisions: interaction.Decisions,
				Context: interaction.Context,
			},
			a3.TextEvent{ID: "assistant", Delta: "Tests passed.\n"},
			a3.ConversationEvent{
				ID: "conversation-1", Provider: a3.Codex, State: a3.ConversationStateCompleted,
				Capabilities: a3.Capabilities{Interactions: true}, ExitCode: 0,
			},
		)
	}
	conversation.result = a3.Result{ID: "conversation-1", Message: "I need approval.\nTests passed.\n"}
	session := newSession(conversation, "Run the tests", ChatOptions{
		MessageID: "assistant-1", TextPartID: "text-1",
		FinishMetadata: map[string]any{"state": "settled"},
	})

	firstResponse := httptest.NewRecorder()
	first, err := session.Serve(context.Background(), firstResponse, decodeTestMessage(t, `{
		"id":"chat-1","trigger":"submit-message","messageId":"user-1",
		"messages":[{"id":"user-1","role":"user","parts":[{"type":"text","text":"Run the tests"}]}]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if first.Complete {
		t.Fatalf("first slice = %#v, want paused", first)
	}
	if conversation.waitCalls != 0 || conversation.stopCalls != 0 {
		t.Fatalf("pause called Wait %d times and Stop %d times", conversation.waitCalls, conversation.stopCalls)
	}
	firstFrames := sseData(firstResponse.Body.String())
	assertToolInputFrame(t, firstFrames, interaction)
	if !containsString(firstFrames, `{"type":"tool-approval-request","approvalId":"interaction-1-approval","toolCallId":"interaction-1"}`) {
		t.Fatalf("first frames do not contain approval request: %#v", firstFrames)
	}
	if !containsString(firstFrames, `{"type":"finish","finishReason":"tool-calls"}`) {
		t.Fatalf("first frames do not pause with tool-calls: %#v", firstFrames)
	}
	if firstFrames[0] != `{"type":"start","messageId":"assistant-1"}` || firstFrames[len(firstFrames)-1] != "[DONE]" {
		t.Fatalf("first frame boundaries = %#v", firstFrames)
	}

	secondResponse := httptest.NewRecorder()
	second, err := session.Serve(context.Background(), secondResponse, decodeTestMessage(t, `{
		"id":"chat-1","trigger":"submit-message","messageId":"assistant-1",
		"messages":[
			{"id":"user-1","role":"user","parts":[{"type":"text","text":"Run the tests"}]},
			{"id":"assistant-1","role":"assistant","parts":[{
				"type":"dynamic-tool","toolName":"a3_approval","toolCallId":"interaction-1",
				"title":"Run tests?",
				"state":"approval-responded","input":{
					"id":"interaction-1","provider":"codex","kind":"permission","title":"Run tests?",
					"message":"The agent wants to run tests.",
					"decisions":[
						{"id":"allow-once","label":"Allow once","description":"Run once","effect":"allow","scope":"once"},
						{"id":"deny","label":"Deny","description":"Do not run","effect":"deny","scope":"once"}
					],
					"questions":[],
					"context":{"tool":"shell","command":"go test ./...","workdir":"","reason":"verify","detail":""}
				},
				"approval":{"id":"interaction-1-approval","approved":true}
			}]}
		]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if !second.Complete || !reflect.DeepEqual(second.Result, conversation.result) {
		t.Fatalf("second slice = %#v, want complete result %#v", second, conversation.result)
	}
	wantResponse := a3.InteractionResponse{ID: "interaction-1", DecisionID: "allow-once"}
	if got := conversation.onlyResponse(t); !reflect.DeepEqual(got, wantResponse) {
		t.Fatalf("interaction response = %#v, want %#v", got, wantResponse)
	}
	secondFrames := sseData(secondResponse.Body.String())
	if secondFrames[0] != `{"type":"start","messageId":"assistant-1"}` {
		t.Fatalf("second start = %s, want same assistant message", secondFrames[0])
	}
	if body := secondResponse.Body.String(); strings.Contains(body, "I need approval") {
		t.Fatalf("second slice replayed already projected text: %s", body)
	}
	if !strings.Contains(secondResponse.Body.String(), "Tests passed") {
		t.Fatalf("second slice omitted resumed text: %s", secondResponse.Body.String())
	}
	if !containsString(secondFrames, `{"type":"finish","finishReason":"stop","messageMetadata":{"state":"settled"}}`) {
		t.Fatalf("second slice omitted settled metadata: %#v", secondFrames)
	}
	if conversation.waitCalls != 1 || conversation.stopCalls != 0 {
		t.Fatalf("completion called Wait %d times and Stop %d times", conversation.waitCalls, conversation.stopCalls)
	}
}

func TestSessionMapsDynamicToolOutputToInteractionResponse(t *testing.T) {
	t.Parallel()

	interaction := a3.InteractionEvent{
		ID: "interaction-form", Provider: a3.Claude, Kind: a3.InteractionKindForm,
		State: a3.InteractionStatePending, Title: "Deploy", Message: "Choose deployment settings.",
		Decisions: []a3.InteractionDecision{{
			ID: "allow-conversation", Label: "Allow for conversation", Effect: a3.InteractionDecisionAllow,
			Scope: a3.InteractionDecisionConversation,
		}},
		Questions: []a3.InteractionQuestion{{
			ID: "environment", Prompt: "Environment", Kind: a3.InteractionQuestionSelect, Required: true,
			Options: []a3.InteractionOption{{ID: "staging", Label: "Staging"}, {ID: "production", Label: "Production"}},
		}},
	}
	conversation := newFakeSessionConversation(interaction)
	conversation.onRespond = func(a3.InteractionResponse) {
		conversation.finish(a3.ConversationEvent{ID: "conversation-1", State: a3.ConversationStateCompleted})
	}
	session := newSession(conversation, "Deploy", ChatOptions{MessageID: "assistant-1"})
	pauseSession(t, session, "Deploy")

	response := httptest.NewRecorder()
	result, err := session.Serve(context.Background(), response, decodeTestMessage(t, `{
		"id":"chat-1","trigger":"submit-message","messageId":"assistant-1",
		"messages":[
			{"id":"user-1","role":"user","parts":[{"type":"text","text":"Deploy"}]},
			{"id":"assistant-1","role":"assistant","parts":[{
				"type":"dynamic-tool","toolName":"a3_interaction","toolCallId":"interaction-form",
				"title":"Deploy",
				"state":"output-available","input":{
					"id":"interaction-form","provider":"claude","kind":"form","title":"Deploy",
					"message":"Choose deployment settings.",
					"decisions":[{"id":"allow-conversation","label":"Allow for conversation","description":"","effect":"allow","scope":"conversation"}],
					"questions":[{"id":"environment","prompt":"Environment","kind":"select","required":true,"options":[{"id":"staging","label":"Staging","description":""},{"id":"production","label":"Production","description":""}]}],
					"context":{"tool":"","command":"","workdir":"","reason":"","detail":""}
				},
				"output":{"decisionId":"allow-conversation","answers":[{"questionId":"environment","values":["production"]}]}
			}]}
		]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if !result.Complete {
		t.Fatalf("result = %#v, want complete", result)
	}
	want := a3.InteractionResponse{
		ID: "interaction-form", DecisionID: "allow-conversation",
		Answers: []a3.InteractionAnswer{{QuestionID: "environment", Values: []string{"production"}}},
	}
	if got := conversation.onlyResponse(t); !reflect.DeepEqual(got, want) {
		t.Fatalf("interaction response = %#v, want %#v", got, want)
	}
}

func TestSessionKeepsSecretAnswersOutOfUIMessageHistory(t *testing.T) {
	t.Parallel()

	interaction := a3.InteractionEvent{
		ID: "interaction-secret", Provider: a3.Pi, Kind: a3.InteractionKindForm,
		State: a3.InteractionStatePending, Title: "Authenticate",
		Questions: []a3.InteractionQuestion{{
			ID: "token", Prompt: "API token", Kind: a3.InteractionQuestionSecret, Required: true,
		}},
	}
	conversation := newFakeSessionConversation(interaction)
	conversation.onRespond = func(a3.InteractionResponse) {
		conversation.finish(a3.ConversationEvent{ID: "conversation-1", State: a3.ConversationStateCompleted})
	}
	session := newSession(conversation, "Authenticate", ChatOptions{MessageID: "assistant-1"})
	pauseSession(t, session, "Authenticate")

	const secret = "never-store-this-token"
	response := httptest.NewRecorder()
	result, err := session.Serve(context.Background(), response, decodeTestMessage(t, `{
		"id":"chat-1","trigger":"submit-message","messageId":"assistant-1",
		"messages":[
			{"id":"user-1","role":"user","parts":[{"type":"text","text":"Authenticate"}]},
			{"id":"assistant-1","role":"assistant","parts":[{
				"type":"dynamic-tool","toolName":"a3_interaction","toolCallId":"interaction-secret",
				"title":"Authenticate",
				"state":"output-available","input":{
					"id":"interaction-secret","provider":"pi","kind":"form","title":"Authenticate","message":"",
					"decisions":[],"questions":[{"id":"token","prompt":"API token","kind":"secret","required":true,"options":[]}],
					"context":{"tool":"","command":"","workdir":"","reason":"","detail":""}
				},
				"output":{"redacted":true}
			}]}
		],
		"a3":{"interactionResponse":{"interactionId":"interaction-secret","answers":[{"questionId":"token","values":["`+secret+`"]}]}}
	}`))
	if err != nil {
		t.Fatalf("Serve error = %v", err)
	}
	if !result.Complete {
		t.Fatalf("result = %#v, want complete", result)
	}
	got := conversation.onlyResponse(t)
	if len(got.Answers) != 1 || !reflect.DeepEqual(got.Answers[0].Values, []string{secret}) {
		t.Fatalf("secret response = %#v", got)
	}
	if strings.Contains(response.Body.String(), secret) || strings.Contains(errString(err), secret) {
		t.Fatalf("secret leaked to UI stream or error: body=%q err=%v", response.Body.String(), err)
	}
}

func TestSessionRejectsSecretMismatchWithoutOpeningSSEOrLeaking(t *testing.T) {
	t.Parallel()

	interaction := a3.InteractionEvent{
		ID: "interaction-secret", Provider: a3.Pi, Kind: a3.InteractionKindForm,
		State: a3.InteractionStatePending, Title: "Authenticate",
		Questions: []a3.InteractionQuestion{{
			ID: "token", Prompt: "API token", Kind: a3.InteractionQuestionSecret, Required: true,
		}},
	}
	conversation := newFakeSessionConversation(interaction)
	session := newSession(conversation, "Authenticate", ChatOptions{MessageID: "assistant-1"})
	pauseSession(t, session, "Authenticate")

	const secret = "do-not-leak-invalid-secret"
	response := httptest.NewRecorder()
	_, err := session.Serve(context.Background(), response, decodeTestMessage(t, `{
		"id":"chat-1","trigger":"submit-message","messageId":"assistant-1",
		"messages":[
			{"id":"user-1","role":"user","parts":[{"type":"text","text":"Authenticate"}]},
			{"id":"assistant-1","role":"assistant","parts":[{
				"type":"dynamic-tool","toolName":"a3_interaction","toolCallId":"interaction-secret",
				"title":"Authenticate","state":"output-available","input":{
					"id":"interaction-secret","provider":"pi","kind":"form","title":"Authenticate","message":"",
					"decisions":[],"questions":[{"id":"token","prompt":"API token","kind":"secret","required":true,"options":[]}],
					"context":{"tool":"","command":"","workdir":"","reason":"","detail":""}
				},"output":{"redacted":true}
			}]}
		],
		"a3":{"interactionResponse":{"interactionId":"interaction-forged","answers":[{"questionId":"token","values":["`+secret+`"]}]}}
	}`))
	if !errors.Is(err, ErrInvalidMessage) {
		t.Fatalf("err = %v, want ErrInvalidMessage", err)
	}
	if strings.Contains(errString(err), secret) {
		t.Fatalf("error leaked secret: %v", err)
	}
	if response.Body.Len() != 0 || response.Header().Get("Content-Type") != "" {
		t.Fatalf("secret mismatch opened SSE: headers=%v body=%q", response.Header(), response.Body.String())
	}
	if len(conversation.responses) != 0 {
		t.Fatalf("secret mismatch reached conversation: %#v", conversation.responses)
	}
}

func TestSessionRetriesAcceptedSecretContinuationWithoutResendingSecret(t *testing.T) {
	t.Parallel()

	interaction := a3.InteractionEvent{
		ID: "interaction-secret", Provider: a3.Pi, Kind: a3.InteractionKindForm,
		State: a3.InteractionStatePending, Title: "Authenticate",
		Questions: []a3.InteractionQuestion{{
			ID: "token", Prompt: "API token", Kind: a3.InteractionQuestionSecret, Required: true,
		}},
	}
	conversation := newFakeSessionConversation(interaction)
	conversation.onRespond = func(a3.InteractionResponse) {
		conversation.appendEvents(a3.TextEvent{ID: "assistant", Delta: "authenticated\n"})
	}
	session := newSession(conversation, "Authenticate", ChatOptions{MessageID: "assistant-1"})
	pauseSession(t, session, "Authenticate")

	const secret = "one-request-only-secret"
	ctx, cancel := context.WithCancel(context.Background())
	interrupted := newCancelingResponse(cancel, 4)
	_, err := session.Serve(ctx, interrupted, decodeTestMessage(t, secretContinuationJSON(secret, true)))
	if !errors.Is(err, ErrAborted) {
		t.Fatalf("interrupted continuation error = %v, want ErrAborted", err)
	}
	if got := len(conversation.responses); got != 1 {
		t.Fatalf("RespondInteraction calls after interruption = %d, want 1", got)
	}

	conversation.finish(a3.ConversationEvent{ID: "conversation-1", State: a3.ConversationStateCompleted})
	response := httptest.NewRecorder()
	result, err := session.Serve(
		context.Background(), response,
		decodeTestMessage(t, secretContinuationJSON("", false)),
	)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Complete {
		t.Fatalf("retry result = %#v, want complete", result)
	}
	if got := len(conversation.responses); got != 1 {
		t.Fatalf("RespondInteraction calls after retry = %d, want 1", got)
	}
	if strings.Contains(response.Body.String(), secret) {
		t.Fatalf("secret leaked into retried stream: %s", response.Body.String())
	}
}

func TestSessionRejectsForgedContinuationBeforeOpeningSSE(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		replace func(string) string
	}{
		{name: "wrong chat", replace: func(body string) string { return strings.Replace(body, `"id":"chat-1"`, `"id":"chat-forged"`, 1) }},
		{name: "wrong message", replace: func(body string) string {
			return strings.Replace(body, `"messageId":"assistant-1"`, `"messageId":"assistant-forged"`, 1)
		}},
		{name: "wrong tool name", replace: func(body string) string {
			return strings.Replace(body, `"toolName":"a3_approval"`, `"toolName":"shell"`, 1)
		}},
		{name: "wrong tool call", replace: func(body string) string {
			return strings.Replace(body, `"toolCallId":"interaction-1"`, `"toolCallId":"interaction-forged"`, 1)
		}},
		{name: "wrong approval", replace: func(body string) string {
			return strings.Replace(body, `"id":"interaction-1-approval"`, `"id":"approval-forged"`, 1)
		}},
		{name: "changed input", replace: func(body string) string {
			return strings.Replace(body, `"title":"Run tests?"`, `"title":"Anything"`, 1)
		}},
	}

	const valid = `{
		"id":"chat-1","trigger":"submit-message","messageId":"assistant-1",
		"messages":[
			{"id":"user-1","role":"user","parts":[{"type":"text","text":"Run the tests"}]},
			{"id":"assistant-1","role":"assistant","parts":[{
				"type":"dynamic-tool","toolName":"a3_approval","toolCallId":"interaction-1",
				"title":"Run tests?",
				"state":"approval-responded","input":{
					"id":"interaction-1","provider":"codex","kind":"permission","title":"Run tests?",
					"message":"The agent wants to run tests.",
					"decisions":[{"id":"allow-once","label":"Allow once","description":"Run once","effect":"allow","scope":"once"},{"id":"deny","label":"Deny","description":"Do not run","effect":"deny","scope":"once"}],
					"questions":[],"context":{"tool":"shell","command":"go test ./...","workdir":"","reason":"verify","detail":""}
				},
				"approval":{"id":"interaction-1-approval","approved":true}
			}]}
		]
	}`

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			conversation := newFakeSessionConversation(binaryApprovalInteraction("interaction-1"))
			session := newSession(conversation, "Run the tests", ChatOptions{MessageID: "assistant-1"})
			pauseSession(t, session, "Run the tests")

			response := httptest.NewRecorder()
			_, err := session.Serve(context.Background(), response, decodeTestMessage(t, tt.replace(valid)))
			if !errors.Is(err, ErrInvalidMessage) {
				t.Fatalf("err = %v, want ErrInvalidMessage", err)
			}
			if response.Body.Len() != 0 || response.Header().Get("Content-Type") != "" {
				t.Fatalf("forged response opened SSE: headers=%v body=%q", response.Header(), response.Body.String())
			}
			if len(conversation.responses) != 0 {
				t.Fatalf("forged response reached conversation: %#v", conversation.responses)
			}
		})
	}
}

func TestSessionRejectsDuplicateContinuationBeforeOpeningSSE(t *testing.T) {
	t.Parallel()

	conversation := newFakeSessionConversation(binaryApprovalInteraction("interaction-1"))
	conversation.onRespond = func(a3.InteractionResponse) {
		conversation.finish(a3.ConversationEvent{ID: "conversation-1", State: a3.ConversationStateCompleted})
	}
	session := newSession(conversation, "Run the tests", ChatOptions{MessageID: "assistant-1"})
	pauseSession(t, session, "Run the tests")
	continuation := decodeTestMessage(t, approvalContinuationJSON())
	if _, err := session.Serve(context.Background(), httptest.NewRecorder(), continuation); err != nil {
		t.Fatal(err)
	}

	response := httptest.NewRecorder()
	_, err := session.Serve(context.Background(), response, continuation)
	if err == nil {
		t.Fatal("duplicate continuation succeeded")
	}
	if response.Body.Len() != 0 || response.Header().Get("Content-Type") != "" {
		t.Fatalf("duplicate response opened SSE: headers=%v body=%q", response.Header(), response.Body.String())
	}
	if got := len(conversation.responses); got != 1 {
		t.Fatalf("RespondInteraction calls = %d, want 1", got)
	}
}

func TestSessionRetriesInitialSliceFromSuccessfullyProjectedCursor(t *testing.T) {
	t.Parallel()

	conversation := newFakeSessionConversation(a3.TextEvent{ID: "assistant", Delta: "already sent\n"})
	session := newSession(conversation, "hello", ChatOptions{MessageID: "assistant-1", TextPartID: "text-1"})
	message := decodeTestMessage(t, `{
		"id":"chat-1","trigger":"submit-message",
		"messages":[{"id":"user-1","role":"user","parts":[{"type":"text","text":"hello"}]}]
	}`)

	ctx, cancel := context.WithCancel(context.Background())
	firstResponse := newCancelingResponse(cancel, 4)
	_, err := session.Serve(ctx, firstResponse, message)
	if !errors.Is(err, ErrAborted) {
		t.Fatalf("first Serve error = %v, want ErrAborted", err)
	}

	conversation.finish(
		a3.TextEvent{ID: "assistant", Delta: "new text\n"},
		a3.ConversationEvent{ID: "conversation-1", State: a3.ConversationStateCompleted},
	)
	secondResponse := httptest.NewRecorder()
	result, err := session.Serve(context.Background(), secondResponse, message)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Complete {
		t.Fatalf("retry result = %#v, want complete", result)
	}
	if strings.Contains(secondResponse.Body.String(), "already sent") {
		t.Fatalf("retry duplicated projected text: %s", secondResponse.Body.String())
	}
	if !strings.Contains(secondResponse.Body.String(), "new text") {
		t.Fatalf("retry omitted new text: %s", secondResponse.Body.String())
	}
}

func TestSessionRetriesAcceptedContinuationWithoutRespondingTwice(t *testing.T) {
	t.Parallel()

	conversation := newFakeSessionConversation(binaryApprovalInteraction("interaction-1"))
	conversation.onRespond = func(a3.InteractionResponse) {
		conversation.appendEvents(a3.TextEvent{ID: "assistant", Delta: "first resumed text\n"})
	}
	session := newSession(conversation, "Run the tests", ChatOptions{
		MessageID: "assistant-1", TextPartID: "text-1",
	})
	pauseSession(t, session, "Run the tests")
	continuation := decodeTestMessage(t, approvalContinuationJSON())

	ctx, cancel := context.WithCancel(context.Background())
	interrupted := newCancelingResponse(cancel, 4)
	_, err := session.Serve(ctx, interrupted, continuation)
	if !errors.Is(err, ErrAborted) {
		t.Fatalf("interrupted continuation error = %v, want ErrAborted", err)
	}
	if got := len(conversation.responses); got != 1 {
		t.Fatalf("RespondInteraction calls after interruption = %d, want 1", got)
	}

	changed := decodeTestMessage(t, strings.Replace(
		approvalContinuationJSON(), `"approved":true`, `"approved":false`, 1,
	))
	changedResponse := httptest.NewRecorder()
	_, err = session.Serve(context.Background(), changedResponse, changed)
	if !errors.Is(err, ErrInvalidMessage) {
		t.Fatalf("changed retry error = %v, want ErrInvalidMessage", err)
	}
	if changedResponse.Body.Len() != 0 || changedResponse.Header().Get("Content-Type") != "" {
		t.Fatalf("changed retry opened SSE: headers=%v body=%q", changedResponse.Header(), changedResponse.Body.String())
	}
	if got := len(conversation.responses); got != 1 {
		t.Fatalf("RespondInteraction calls after changed retry = %d, want 1", got)
	}

	conversation.finish(
		a3.TextEvent{ID: "assistant", Delta: "second resumed text\n"},
		a3.ConversationEvent{ID: "conversation-1", State: a3.ConversationStateCompleted},
	)
	response := httptest.NewRecorder()
	result, err := session.Serve(context.Background(), response, continuation)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Complete {
		t.Fatalf("retry result = %#v, want complete", result)
	}
	if got := len(conversation.responses); got != 1 {
		t.Fatalf("RespondInteraction calls after retry = %d, want 1", got)
	}
	if strings.Contains(response.Body.String(), "first resumed text") {
		t.Fatalf("retry duplicated projected text: %s", response.Body.String())
	}
	if !strings.Contains(response.Body.String(), "second resumed text") {
		t.Fatalf("retry omitted new text: %s", response.Body.String())
	}
}

func TestSessionRejectsChangedDynamicOutputAfterContinuationWasAccepted(t *testing.T) {
	t.Parallel()

	interaction := a3.InteractionEvent{
		ID: "interaction-form", Provider: a3.Claude, Kind: a3.InteractionKindForm,
		State: a3.InteractionStatePending, Title: "Deploy", Message: "Choose an environment.",
		Questions: []a3.InteractionQuestion{{
			ID: "environment", Prompt: "Environment", Kind: a3.InteractionQuestionSelect, Required: true,
			Options: []a3.InteractionOption{{ID: "staging", Label: "Staging"}, {ID: "production", Label: "Production"}},
		}},
	}
	conversation := newFakeSessionConversation(interaction)
	conversation.onRespond = func(a3.InteractionResponse) {
		conversation.appendEvents(a3.TextEvent{ID: "assistant", Delta: "deployment selected\n"})
	}
	session := newSession(conversation, "Deploy", ChatOptions{MessageID: "assistant-1"})
	pauseSession(t, session, "Deploy")

	accepted := decodeTestMessage(t, formContinuationJSON("production"))
	ctx, cancel := context.WithCancel(context.Background())
	interrupted := newCancelingResponse(cancel, 4)
	_, err := session.Serve(ctx, interrupted, accepted)
	if !errors.Is(err, ErrAborted) {
		t.Fatalf("interrupted continuation error = %v, want ErrAborted", err)
	}
	if got := len(conversation.responses); got != 1 {
		t.Fatalf("RespondInteraction calls after interruption = %d, want 1", got)
	}

	changedResponse := httptest.NewRecorder()
	_, err = session.Serve(
		context.Background(), changedResponse,
		decodeTestMessage(t, formContinuationJSON("staging")),
	)
	if !errors.Is(err, ErrInvalidMessage) {
		t.Fatalf("changed retry error = %v, want ErrInvalidMessage", err)
	}
	if changedResponse.Body.Len() != 0 || changedResponse.Header().Get("Content-Type") != "" {
		t.Fatalf("changed retry opened SSE: headers=%v body=%q", changedResponse.Header(), changedResponse.Body.String())
	}
	if got := len(conversation.responses); got != 1 {
		t.Fatalf("RespondInteraction calls after changed retry = %d, want 1", got)
	}

	conversation.finish(a3.ConversationEvent{ID: "conversation-1", State: a3.ConversationStateCompleted})
	result, err := session.Serve(context.Background(), httptest.NewRecorder(), accepted)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Complete {
		t.Fatalf("retry result = %#v, want complete", result)
	}
	if got := len(conversation.responses); got != 1 {
		t.Fatalf("RespondInteraction calls after valid retry = %d, want 1", got)
	}
}

func TestSessionRejectsStaleResponseThenDrainsTerminalReplay(t *testing.T) {
	t.Parallel()

	interaction := binaryApprovalInteraction("interaction-1")
	conversation := newFakeSessionConversation(interaction)
	session := newSession(conversation, "Run the tests", ChatOptions{MessageID: "assistant-1"})
	pauseSession(t, session, "Run the tests")
	conversation.respondErr = a3.ErrInteractionClosed
	conversation.finish(
		a3.InteractionEvent{
			ID: interaction.ID, Provider: interaction.Provider, Kind: interaction.Kind,
			State: a3.InteractionStateCanceled, Title: interaction.Title,
			Message: interaction.Message, Decisions: interaction.Decisions,
		},
		a3.ConversationEvent{ID: "conversation-1", State: a3.ConversationStateCompleted},
	)
	continuation := decodeTestMessage(t, approvalContinuationJSON())

	staleResponse := httptest.NewRecorder()
	_, err := session.Serve(context.Background(), staleResponse, continuation)
	if !errors.Is(err, a3.ErrInteractionClosed) {
		t.Fatalf("stale Serve error = %v, want ErrInteractionClosed", err)
	}
	if staleResponse.Body.Len() != 0 || staleResponse.Header().Get("Content-Type") != "" {
		t.Fatalf("stale response opened SSE: headers=%v body=%q", staleResponse.Header(), staleResponse.Body.String())
	}
	if got := len(conversation.responses); got != 1 {
		t.Fatalf("RespondInteraction calls after stale response = %d, want 1", got)
	}

	drainResponse := httptest.NewRecorder()
	result, err := session.Serve(context.Background(), drainResponse, continuation)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Complete {
		t.Fatalf("drain result = %#v, want complete", result)
	}
	if got := len(conversation.responses); got != 1 {
		t.Fatalf("RespondInteraction calls after drain = %d, want 1", got)
	}
	if !strings.Contains(drainResponse.Body.String(), `"state":"canceled"`) {
		t.Fatalf("drain omitted terminal interaction: %s", drainResponse.Body.String())
	}
}

func TestSessionRejectsConcurrentServeBeforeOpeningSSE(t *testing.T) {
	t.Parallel()

	conversation := newFakeSessionConversation()
	session := newSession(conversation, "hello", ChatOptions{MessageID: "assistant-1"})
	message := decodeTestMessage(t, `{
		"id":"chat-1","trigger":"submit-message",
		"messages":[{"id":"user-1","role":"user","parts":[{"type":"text","text":"hello"}]}]
	}`)
	ctx, cancel := context.WithCancel(context.Background())
	firstDone := make(chan error, 1)
	go func() {
		_, err := session.Serve(ctx, httptest.NewRecorder(), message)
		firstDone <- err
	}()
	conversation.waitForStream(t)

	response := httptest.NewRecorder()
	_, err := session.Serve(context.Background(), response, message)
	if !errors.Is(err, ErrSessionBusy) {
		t.Fatalf("concurrent Serve error = %v, want ErrSessionBusy", err)
	}
	if response.Body.Len() != 0 || response.Header().Get("Content-Type") != "" {
		t.Fatalf("concurrent Serve opened SSE: headers=%v body=%q", response.Header(), response.Body.String())
	}
	cancel()
	if err := <-firstDone; !errors.Is(err, ErrAborted) {
		t.Fatalf("first Serve error = %v, want ErrAborted", err)
	}
}

func TestSessionCancelPolicySettlesConversationOnDisconnect(t *testing.T) {
	t.Parallel()

	wantResult := a3.Result{ID: "conversation-1", ExitCode: -1}
	conversation := newFakeSessionConversation(a3.TextEvent{ID: "assistant", Delta: "partial\n"})
	conversation.result = wantResult
	session := newSession(conversation, "hello", ChatOptions{
		MessageID: "assistant-1", DisconnectPolicy: CancelConversation,
	})
	message := decodeTestMessage(t, `{
		"id":"chat-1","trigger":"submit-message",
		"messages":[{"id":"user-1","role":"user","parts":[{"type":"text","text":"hello"}]}]
	}`)
	ctx, cancel := context.WithCancel(context.Background())
	response := newCancelingResponse(cancel, 4)

	result, err := session.Serve(ctx, response, message)
	if !errors.Is(err, ErrAborted) {
		t.Fatalf("Serve error = %v, want ErrAborted", err)
	}
	if !result.Complete || !reflect.DeepEqual(result.Result, wantResult) {
		t.Fatalf("result = %#v, want complete %#v", result, wantResult)
	}
	if conversation.stopCalls != 1 || conversation.waitCalls != 1 {
		t.Fatalf("disconnect called Stop %d times and Wait %d times", conversation.stopCalls, conversation.waitCalls)
	}
}

func TestSessionStopDelegatesToConversation(t *testing.T) {
	t.Parallel()

	wantErr := errors.New("stop failed")
	conversation := newFakeSessionConversation()
	conversation.stopErr = wantErr
	session := newSession(conversation, "hello", ChatOptions{})

	err := session.Stop(context.Background())
	if !errors.Is(err, wantErr) {
		t.Fatalf("Stop error = %v, want %v", err, wantErr)
	}
	if conversation.stopCalls != 1 {
		t.Fatalf("Stop calls = %d, want 1", conversation.stopCalls)
	}
}

func TestStartSessionRejectsInvalidConstruction(t *testing.T) {
	t.Parallel()

	if _, err := StartSession(context.Background(), nil, a3.Request{}, ChatOptions{}); err == nil {
		t.Fatal("StartSession with nil client succeeded")
	}
	client := a3.New()
	defer client.Close()
	if _, err := StartSession(context.Background(), client, a3.Request{}, ChatOptions{DisconnectPolicy: 99}); err == nil {
		t.Fatal("StartSession with invalid options succeeded")
	}
}

func binaryApprovalInteraction(id string) a3.InteractionEvent {
	return a3.InteractionEvent{
		ID: id, Provider: a3.Codex, Kind: a3.InteractionKindPermission,
		State: a3.InteractionStatePending, Title: "Run tests?", Message: "The agent wants to run tests.",
		Decisions: []a3.InteractionDecision{
			{ID: "allow-once", Label: "Allow once", Description: "Run once", Effect: a3.InteractionDecisionAllow, Scope: a3.InteractionDecisionOnce},
			{ID: "deny", Label: "Deny", Description: "Do not run", Effect: a3.InteractionDecisionDeny, Scope: a3.InteractionDecisionOnce},
		},
		Context: a3.InteractionContext{Tool: "shell", Command: "go test ./...", Reason: "verify"},
	}
}

func pauseSession(t *testing.T, session *Session, prompt string) []string {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"id": "chat-1", "trigger": "submit-message", "messageId": "user-1",
		"messages": []any{map[string]any{
			"id": "user-1", "role": "user",
			"parts": []any{map[string]any{"type": "text", "text": prompt}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	result, err := session.Serve(context.Background(), response, decodeTestMessage(t, string(body)))
	if err != nil {
		t.Fatal(err)
	}
	if result.Complete {
		t.Fatalf("pause result = %#v, want incomplete", result)
	}
	return sseData(response.Body.String())
}

func assertToolInputFrame(t *testing.T, frames []string, interaction a3.InteractionEvent) {
	t.Helper()
	for _, frame := range frames {
		var value struct {
			Type       string          `json:"type"`
			ToolCallID string          `json:"toolCallId"`
			ToolName   string          `json:"toolName"`
			Dynamic    bool            `json:"dynamic"`
			Input      json.RawMessage `json:"input"`
		}
		if err := json.Unmarshal([]byte(frame), &value); err != nil || value.Type != "tool-input-available" {
			continue
		}
		wantToolName := "a3_interaction"
		if isBinaryApproval(interaction) {
			wantToolName = "a3_approval"
		}
		if value.ToolCallID != interaction.ID || value.ToolName != wantToolName || !value.Dynamic {
			t.Fatalf("tool input envelope = %#v", value)
		}
		var input struct {
			ID        string                   `json:"id"`
			Provider  a3.Provider              `json:"provider"`
			Kind      a3.InteractionKind       `json:"kind"`
			Decisions []a3.InteractionDecision `json:"decisions"`
		}
		if err := json.Unmarshal(value.Input, &input); err != nil {
			t.Fatal(err)
		}
		if input.ID != interaction.ID || input.Provider != interaction.Provider || input.Kind != interaction.Kind || !reflect.DeepEqual(input.Decisions, interaction.Decisions) {
			t.Fatalf("tool input = %#v, want interaction %#v", input, interaction)
		}
		return
	}
	t.Fatalf("frames do not contain tool input: %#v", frames)
}

func approvalContinuationJSON() string {
	return `{
		"id":"chat-1","trigger":"submit-message","messageId":"assistant-1",
		"messages":[
			{"id":"user-1","role":"user","parts":[{"type":"text","text":"Run the tests"}]},
			{"id":"assistant-1","role":"assistant","parts":[{
				"type":"dynamic-tool","toolName":"a3_approval","toolCallId":"interaction-1",
				"title":"Run tests?",
				"state":"approval-responded","input":{
					"id":"interaction-1","provider":"codex","kind":"permission","title":"Run tests?","message":"The agent wants to run tests.",
					"decisions":[{"id":"allow-once","label":"Allow once","description":"Run once","effect":"allow","scope":"once"},{"id":"deny","label":"Deny","description":"Do not run","effect":"deny","scope":"once"}],
					"questions":[],"context":{"tool":"shell","command":"go test ./...","workdir":"","reason":"verify","detail":""}
				},
				"approval":{"id":"interaction-1-approval","approved":true,"reason":"approved in fixture"}
			}]}
		]
	}`
}

func formContinuationJSON(environment string) string {
	return `{
		"id":"chat-1","trigger":"submit-message","messageId":"assistant-1",
		"messages":[
			{"id":"user-1","role":"user","parts":[{"type":"text","text":"Deploy"}]},
			{"id":"assistant-1","role":"assistant","parts":[{
				"type":"dynamic-tool","toolName":"a3_interaction","toolCallId":"interaction-form",
				"title":"Deploy","state":"output-available","input":{
					"id":"interaction-form","provider":"claude","kind":"form","title":"Deploy","message":"Choose an environment.",
					"decisions":[],"questions":[{"id":"environment","prompt":"Environment","kind":"select","required":true,"options":[{"id":"staging","label":"Staging","description":""},{"id":"production","label":"Production","description":""}]}],
					"context":{"tool":"","command":"","workdir":"","reason":"","detail":""}
				},"output":{"answers":[{"questionId":"environment","values":["` + environment + `"]}]}
			}]}
		]
	}`
}

func secretContinuationJSON(secret string, includeResponse bool) string {
	a3Response := ""
	if includeResponse {
		a3Response = `,"a3":{"interactionResponse":{"interactionId":"interaction-secret","answers":[{"questionId":"token","values":["` + secret + `"]}]}}`
	}
	return `{
		"id":"chat-1","trigger":"submit-message","messageId":"assistant-1",
		"messages":[
			{"id":"user-1","role":"user","parts":[{"type":"text","text":"Authenticate"}]},
			{"id":"assistant-1","role":"assistant","parts":[{
				"type":"dynamic-tool","toolName":"a3_interaction","toolCallId":"interaction-secret",
				"title":"Authenticate","state":"output-available","input":{
					"id":"interaction-secret","provider":"pi","kind":"form","title":"Authenticate","message":"",
					"decisions":[],"questions":[{"id":"token","prompt":"API token","kind":"secret","required":true,"options":[]}],
					"context":{"tool":"","command":"","workdir":"","reason":"","detail":""}
				},"output":{"redacted":true}
			}]}
		]` + a3Response + `
	}`
}

func decodeTestMessage(t *testing.T, body string) Message {
	t.Helper()
	message, err := DecodeMessage(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return message
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

type fakeSessionConversation struct {
	mu          sync.Mutex
	events      []a3.StreamEvent
	closed      bool
	result      a3.Result
	waitErr     error
	stopErr     error
	respondErr  error
	responses   []a3.InteractionResponse
	onRespond   func(a3.InteractionResponse)
	waitCalls   int
	stopCalls   int
	streamCalls int
	streamed    chan struct{}
	streamOnce  sync.Once
}

func newFakeSessionConversation(events ...a3.StreamEvent) *fakeSessionConversation {
	return &fakeSessionConversation{
		events:   append([]a3.StreamEvent(nil), events...),
		streamed: make(chan struct{}),
	}
}

func (c *fakeSessionConversation) ID() string { return "conversation-1" }

func (c *fakeSessionConversation) Stream(context.Context) <-chan a3.StreamEvent {
	c.mu.Lock()
	c.streamCalls++
	c.streamOnce.Do(func() { close(c.streamed) })
	events := append([]a3.StreamEvent(nil), c.events...)
	closed := c.closed
	c.mu.Unlock()

	stream := make(chan a3.StreamEvent, len(events))
	for _, event := range events {
		stream <- event
	}
	if closed {
		close(stream)
	}
	return stream
}

func (c *fakeSessionConversation) waitForStream(t *testing.T) {
	t.Helper()
	select {
	case <-c.streamed:
	case <-time.After(5 * time.Second):
		t.Fatal("session did not subscribe to conversation stream")
	}
}

func (c *fakeSessionConversation) RespondInteraction(_ context.Context, response a3.InteractionResponse) error {
	c.mu.Lock()
	c.responses = append(c.responses, response)
	onRespond := c.onRespond
	respondErr := c.respondErr
	c.mu.Unlock()
	if onRespond != nil {
		onRespond(response)
	}
	return respondErr
}

func (c *fakeSessionConversation) Wait(context.Context) (a3.Result, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.waitCalls++
	return c.result, c.waitErr
}

func (c *fakeSessionConversation) Stop(context.Context, bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stopCalls++
	return c.stopErr
}

func (c *fakeSessionConversation) finish(events ...a3.StreamEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, events...)
	c.closed = true
}

func (c *fakeSessionConversation) appendEvents(events ...a3.StreamEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, events...)
}

func (c *fakeSessionConversation) onlyResponse(t *testing.T) a3.InteractionResponse {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.responses) != 1 {
		t.Fatalf("responses = %#v, want one", c.responses)
	}
	return c.responses[0]
}

var _ sessionConversation = (*fakeSessionConversation)(nil)
