package main

import (
	"bytes"
	"context"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/grafana/a3"
)

func TestUnattendedInteractionHandlerCancels(t *testing.T) {
	t.Parallel()

	response, err := unattendedInteractionHandler(context.Background(), a3.InteractionEvent{
		ID: "permission-1", Kind: a3.InteractionKind("permission"), Status: a3.StatusRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !response.Cancel || len(response.ChoiceIDs) != 0 || response.Text != "" {
		t.Fatalf("response = %#v, want cancellation only", response)
	}
}

func TestParseInteractionResponse(t *testing.T) {
	t.Parallel()

	interaction := a3.InteractionEvent{
		ID: "question-1",
		Choices: []a3.InteractionChoice{
			{ID: "allow", Label: "Allow"},
			{ID: "deny", Label: "Deny"},
		},
	}
	tests := []struct {
		name        string
		interaction a3.InteractionEvent
		line        string
		want        a3.InteractionResponse
		wantErr     bool
	}{
		{name: "choice ID", interaction: interaction, line: "allow", want: a3.InteractionResponse{ChoiceIDs: []string{"allow"}}},
		{name: "choice number", interaction: interaction, line: "2", want: a3.InteractionResponse{ChoiceIDs: []string{"deny"}}},
		{name: "cancel", interaction: interaction, line: "/cancel", want: a3.InteractionResponse{Cancel: true}},
		{name: "invalid choice", interaction: interaction, line: "maybe", wantErr: true},
		{
			name:        "multiple choices",
			interaction: a3.InteractionEvent{Multiple: true, Choices: interaction.Choices},
			line:        "1,deny", want: a3.InteractionResponse{ChoiceIDs: []string{"allow", "deny"}},
		},
		{
			name:        "too many choices",
			interaction: interaction,
			line:        "allow,deny", wantErr: true,
		},
		{
			name:        "free text",
			interaction: a3.InteractionEvent{AllowText: true},
			line:        "because it is safe", want: a3.InteractionResponse{Text: "because it is safe"},
		},
		{
			name:        "free text alongside choices",
			interaction: a3.InteractionEvent{AllowText: true, Choices: interaction.Choices},
			line:        "use the staging account", want: a3.InteractionResponse{Text: "use the staging account"},
		},
		{name: "empty", interaction: a3.InteractionEvent{AllowText: true}, line: "", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			got, err := parseInteractionResponse(test.interaction, test.line)
			if (err != nil) != test.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, test.wantErr)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("response = %#v, want %#v", got, test.want)
			}
		})
	}
}

func TestForwardInteractiveInputRoutesInteractionReplies(t *testing.T) {
	t.Parallel()

	conversation := &recordingInteractiveConversation{}
	interactions := make(chan a3.InteractionEvent, 1)
	interactions <- a3.InteractionEvent{
		ID: "permission-1", Status: a3.StatusRunning,
		Choices: []a3.InteractionChoice{{ID: "allow", Label: "Allow"}},
	}
	close(interactions)

	var stderr bytes.Buffer
	forwardInteractiveInput(
		context.Background(), strings.NewReader("1\nfollow up\n"), &conversation.input,
		conversation, interactions, &stderr,
	)

	if got := conversation.responses(); !reflect.DeepEqual(got, []recordedInteractionReply{{
		id: "permission-1", response: a3.InteractionResponse{ChoiceIDs: []string{"allow"}},
	}}) {
		t.Fatalf("replies = %#v", got)
	}
	if got := conversation.input.String(); got != "follow up" {
		t.Fatalf("provider input = %q, want follow-up line", got)
	}
	if !conversation.input.closed {
		t.Fatal("provider input was not closed at stdin EOF")
	}
	if stderr.String() != "" {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestForwardInteractiveInputRetriesInvalidInteractionReply(t *testing.T) {
	t.Parallel()

	conversation := &recordingInteractiveConversation{replyErrors: []error{a3.ErrInteractionInvalid}}
	interactions := make(chan a3.InteractionEvent, 1)
	interactions <- a3.InteractionEvent{
		ID: "permission-1", Status: a3.StatusRunning,
		Choices: []a3.InteractionChoice{{ID: "allow", Label: "Allow"}},
	}
	close(interactions)

	var stderr bytes.Buffer
	forwardInteractiveInput(
		context.Background(), strings.NewReader("1\n1\n"), &conversation.input,
		conversation, interactions, &stderr,
	)

	if got := conversation.responses(); len(got) != 2 {
		t.Fatalf("replies = %#v, want two attempts", got)
	}
	if !strings.Contains(stderr.String(), "interaction response invalid") {
		t.Fatalf("stderr = %q, want retry explanation", stderr.String())
	}
}

func TestForwardInteractiveInputCancelsInteractionAfterStdinEOF(t *testing.T) {
	t.Parallel()

	conversation := &recordingInteractiveConversation{}
	interactions := make(chan a3.InteractionEvent, 1)
	interactions <- a3.InteractionEvent{ID: "question-1", Status: a3.StatusRunning, AllowText: true}
	close(interactions)

	forwardInteractiveInput(context.Background(), strings.NewReader(""), &conversation.input, conversation, interactions, &bytes.Buffer{})

	if got := conversation.responses(); !reflect.DeepEqual(got, []recordedInteractionReply{{
		id: "question-1", response: a3.InteractionResponse{Cancel: true},
	}}) {
		t.Fatalf("replies = %#v, want fail-closed cancellation", got)
	}
}

type recordedInteractionReply struct {
	id       string
	response a3.InteractionResponse
}

type recordingInteractiveConversation struct {
	mu          sync.Mutex
	input       recordingWriteCloser
	replies     []recordedInteractionReply
	replyErrors []error
}

func (c *recordingInteractiveConversation) InteractionReply(_ context.Context, id string, response a3.InteractionResponse) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.replies = append(c.replies, recordedInteractionReply{id: id, response: response})
	if len(c.replyErrors) == 0 {
		return nil
	}
	err := c.replyErrors[0]
	c.replyErrors = c.replyErrors[1:]
	return err
}

func (c *recordingInteractiveConversation) responses() []recordedInteractionReply {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]recordedInteractionReply(nil), c.replies...)
}

type recordingWriteCloser struct {
	bytes.Buffer
	closed bool
}

func (w *recordingWriteCloser) Close() error {
	w.closed = true
	return nil
}

func TestStructuredQuestionsAcceptChoicesAndGroupedJSON(t *testing.T) {
	q := a3.InteractionQuestion{ID: "db", Text: "Database?", Options: []a3.QuestionOption{{Label: "Postgres"}, {Label: "SQLite"}}}
	one := a3.InteractionEvent{Kind: a3.InteractionKindQuestion, Questions: []a3.InteractionQuestion{q}}
	got, err := parseInteractionResponse(one, "2")
	if err != nil || len(got.Answers["db"].Selected) != 1 || got.Answers["db"].Selected[0] != "SQLite" {
		t.Fatalf("answer=%+v err=%v", got, err)
	}
	group := one
	group.Questions = append(group.Questions, a3.InteractionQuestion{ID: "name", Text: "Name?", AllowText: true})
	got, err = parseInteractionResponse(group, `{"db":{"selected":["Postgres"]},"name":{"text":"demo"}}`)
	if err != nil || got.Answers["name"].Text != "demo" {
		t.Fatalf("answer=%+v err=%v", got, err)
	}
	if _, err := parseInteractionResponse(group, `{"db":{"selected":["Other"]}}`); err == nil {
		t.Fatal("invalid grouped answer accepted")
	}
}
