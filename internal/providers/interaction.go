package providers

import (
	"context"
	"errors"
	"time"
)

// ErrInteractionClosed tells the public broker that the provider settled a
// request before the caller's response reached native I/O.
var ErrInteractionClosed = errors.New("provider interaction closed")

// InteractionKind classifies a provider-owned request without exposing its
// native payload.
type InteractionKind string

const (
	InteractionKindPermission InteractionKind = "permission"
	InteractionKindQuestion   InteractionKind = "question"
	InteractionKindForm       InteractionKind = "form"
)

// InteractionDecisionEffect describes the outcome of a provider decision.
type InteractionDecisionEffect string

const (
	InteractionDecisionAllow InteractionDecisionEffect = "allow"
	InteractionDecisionDeny  InteractionDecisionEffect = "deny"
)

// InteractionDecisionScope describes how long a provider decision applies.
type InteractionDecisionScope string

const (
	InteractionScopeOnce         InteractionDecisionScope = "once"
	InteractionScopeConversation InteractionDecisionScope = "conversation"
	InteractionScopePersistent   InteractionDecisionScope = "persistent"
)

// InteractionQuestionKind describes the answer shape a provider accepts.
type InteractionQuestionKind string

const (
	InteractionQuestionText        InteractionQuestionKind = "text"
	InteractionQuestionSecret      InteractionQuestionKind = "secret"
	InteractionQuestionSelect      InteractionQuestionKind = "select"
	InteractionQuestionMultiSelect InteractionQuestionKind = "multi-select"
	InteractionQuestionConfirm     InteractionQuestionKind = "confirm"
	InteractionQuestionEditor      InteractionQuestionKind = "editor"
)

// Interaction is the normalized provider boundary. Response closures retain
// all native IDs and values inside the provider package.
type Interaction struct {
	Kind      InteractionKind
	Title     string
	Message   string
	Decisions []InteractionDecision
	Questions []InteractionQuestion
	Context   InteractionContext
	Deadline  time.Time
	Validate  func(InteractionResponse) error
	Respond   func(context.Context, InteractionResponse) error
}

type InteractionDecision struct {
	Label       string
	Description string
	Effect      InteractionDecisionEffect
	Scope       InteractionDecisionScope
}

type InteractionQuestion struct {
	Prompt   string
	Kind     InteractionQuestionKind
	Required bool
	Options  []InteractionOption
}

type InteractionOption struct {
	Label       string
	Description string
}

type InteractionContext struct {
	Tool    string
	Command string
	Workdir string
	Reason  string
	Detail  string
}

// InteractionResponse contains positions in the ordered normalized request,
// never public or native IDs.
type InteractionResponse struct {
	Decision int
	Answers  []InteractionAnswer
	Cancel   bool
}

type InteractionAnswer struct {
	Question int
	Values   []string
	Options  []int
}

// RunCancellableWrite runs one serialized transport write. When ctx is
// canceled, closeTransport must interrupt the in-flight write; the function
// then joins its owned goroutine before returning.
func RunCancellableWrite(ctx context.Context, closeTransport func() error, write func() error) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		if closeTransport == nil {
			return err
		}
		return errors.Join(err, closeTransport())
	}
	if ctx.Done() == nil || closeTransport == nil {
		return write()
	}

	done := make(chan error, 1)
	go func() {
		done <- write()
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	select {
	case err := <-done:
		return err
	default:
	}
	closeErr := closeTransport()
	writeErr := <-done
	return errors.Join(ctx.Err(), closeErr, writeErr)
}

// InteractionHandle lets a protocol reader settle a request that the provider
// resolved independently of a caller response.
type InteractionHandle interface {
	Resolve()
	Cancel()
	Fail(error)
}
