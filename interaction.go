package a3

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/grafana/a3/internal/providers"
)

// InteractionMode controls provider-initiated requests. Its zero value denies
// requests without exposing them or waiting for caller input.
type InteractionMode string

const (
	InteractionDeny  InteractionMode = ""
	InteractionRelay InteractionMode = "relay"
)

type InteractionKind string

const (
	InteractionKindPermission InteractionKind = "permission"
	InteractionKindQuestion   InteractionKind = "question"
	InteractionKindForm       InteractionKind = "form"
)

type InteractionState string

const (
	InteractionStatePending  InteractionState = "pending"
	InteractionStateResolved InteractionState = "resolved"
	InteractionStateCanceled InteractionState = "canceled"
	InteractionStateFailed   InteractionState = "failed"
)

type InteractionDecisionEffect string

const (
	InteractionDecisionAllow InteractionDecisionEffect = "allow"
	InteractionDecisionDeny  InteractionDecisionEffect = "deny"
)

type InteractionDecisionScope string

const (
	InteractionDecisionOnce         InteractionDecisionScope = "once"
	InteractionDecisionConversation InteractionDecisionScope = "conversation"
	InteractionDecisionPersistent   InteractionDecisionScope = "persistent"
)

type InteractionQuestionKind string

const (
	InteractionQuestionText        InteractionQuestionKind = "text"
	InteractionQuestionSecret      InteractionQuestionKind = "secret"
	InteractionQuestionSelect      InteractionQuestionKind = "select"
	InteractionQuestionMultiSelect InteractionQuestionKind = "multi-select"
	InteractionQuestionConfirm     InteractionQuestionKind = "confirm"
	InteractionQuestionEditor      InteractionQuestionKind = "editor"
)

const providerCancellationTimeout = 250 * time.Millisecond

// InteractionEvent is a provider-neutral request lifecycle event. IDs are
// synthetic and opaque; terminal events repeat the request without answers.
type InteractionEvent struct {
	ID        string
	Provider  Provider
	Kind      InteractionKind
	State     InteractionState
	Title     string
	Message   string
	Decisions []InteractionDecision
	Questions []InteractionQuestion
	Context   InteractionContext
	Deadline  time.Time
	Time      time.Time
}

func (InteractionEvent) streamEvent() {}

type InteractionDecision struct {
	ID          string
	Label       string
	Description string
	Effect      InteractionDecisionEffect
	Scope       InteractionDecisionScope
}

type InteractionQuestion struct {
	ID       string
	Prompt   string
	Kind     InteractionQuestionKind
	Required bool
	Options  []InteractionOption
}

type InteractionOption struct {
	ID          string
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

type InteractionResponse struct {
	ID         string
	DecisionID string
	Answers    []InteractionAnswer
	Cancel     bool
}

type InteractionAnswer struct {
	QuestionID string
	Values     []string
}

var (
	ErrInteractionUnsupported     = errors.New("a3: interactions unsupported")
	ErrInteractionUnknown         = errors.New("a3: unknown interaction")
	ErrInteractionClosed          = errors.New("a3: interaction closed")
	ErrInteractionInvalidResponse = errors.New("a3: invalid interaction response")
)

type interactionBroker struct {
	conversation *Conversation

	mu         sync.Mutex
	registerWG sync.WaitGroup
	deadlineWG sync.WaitGroup
	publishWG  sync.WaitGroup
	entries    map[string]*interactionEntry
	order      []string
	closed     bool
	closeDone  chan struct{}
}

type interactionEntry struct {
	event         InteractionEvent
	request       providers.Interaction
	decisions     map[string]int
	questions     map[string]int
	options       []map[string]int
	responding    bool
	terminal      bool
	deadline      *time.Timer
	respondCancel context.CancelFunc
}

func newInteractionBroker(conversation *Conversation) *interactionBroker {
	return &interactionBroker{
		conversation: conversation,
		entries:      make(map[string]*interactionEntry),
		closeDone:    make(chan struct{}),
	}
}

func (r *Conversation) RespondInteraction(ctx context.Context, response InteractionResponse) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if !r.capabilities.Interactions || r.interactions == nil {
		return ErrInteractionUnsupported
	}
	return r.interactions.respond(ctx, response)
}

func (r *Conversation) registerProviderInteraction(request providers.Interaction) providers.InteractionHandle {
	if r.interactions == nil {
		return closedInteractionHandle{}
	}
	return r.interactions.register(request)
}

func (b *interactionBroker) register(request providers.Interaction) providers.InteractionHandle {
	now := time.Now()
	event := InteractionEvent{
		ID:       newInteractionID(),
		Provider: b.conversation.req.Provider,
		Kind:     InteractionKind(request.Kind),
		State:    InteractionStatePending,
		Title:    request.Title,
		Message:  request.Message,
		Context: InteractionContext{
			Tool: request.Context.Tool, Command: request.Context.Command,
			Workdir: request.Context.Workdir, Reason: request.Context.Reason,
			Detail: request.Context.Detail,
		},
		Deadline: request.Deadline,
		Time:     now,
	}
	entry := &interactionEntry{
		event: event, request: request,
		decisions: make(map[string]int),
		questions: make(map[string]int),
	}
	for index, decision := range request.Decisions {
		id := newInteractionPartID()
		entry.decisions[id] = index
		event.Decisions = append(event.Decisions, InteractionDecision{
			ID: id, Label: decision.Label, Description: decision.Description,
			Effect: InteractionDecisionEffect(decision.Effect),
			Scope:  InteractionDecisionScope(decision.Scope),
		})
	}
	entry.options = make([]map[string]int, len(request.Questions))
	for questionIndex, question := range request.Questions {
		id := newInteractionPartID()
		entry.questions[id] = questionIndex
		publicQuestion := InteractionQuestion{
			ID: id, Prompt: question.Prompt,
			Kind: InteractionQuestionKind(question.Kind), Required: question.Required,
		}
		entry.options[questionIndex] = make(map[string]int)
		for optionIndex, option := range question.Options {
			optionID := newInteractionPartID()
			entry.options[questionIndex][optionID] = optionIndex
			publicQuestion.Options = append(publicQuestion.Options, InteractionOption{
				ID: optionID, Label: option.Label, Description: option.Description,
			})
		}
		event.Questions = append(event.Questions, publicQuestion)
	}
	entry.event = event

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return closedInteractionHandle{}
	}
	b.registerWG.Add(1)
	b.entries[event.ID] = entry
	b.order = append(b.order, event.ID)
	if !request.Deadline.IsZero() {
		b.deadlineWG.Add(1)
	}
	b.mu.Unlock()
	defer b.registerWG.Done()

	b.conversation.appendInteractionEvent(event)
	b.armDeadline(event.ID, request.Deadline)
	return brokerInteractionHandle{broker: b, id: event.ID}
}

func (b *interactionBroker) armDeadline(id string, deadline time.Time) {
	if deadline.IsZero() {
		return
	}
	duration := time.Until(deadline)
	if duration < 0 {
		duration = 0
	}
	timer := time.AfterFunc(duration, func() {
		defer b.deadlineWG.Done()
		b.timeout(id)
	})
	b.mu.Lock()
	entry := b.entries[id]
	if entry == nil || entry.terminal {
		b.mu.Unlock()
		if timer.Stop() {
			b.deadlineWG.Done()
		}
		return
	}
	entry.deadline = timer
	b.mu.Unlock()
}

func (b *interactionBroker) timeout(id string) {
	b.mu.Lock()
	entry := b.entries[id]
	if entry == nil || entry.terminal {
		b.mu.Unlock()
		return
	}
	if entry.responding {
		b.mu.Unlock()
		b.terminalize(id, InteractionStateCanceled)
		return
	}
	entry.responding = true
	respond := entry.request.Respond
	b.mu.Unlock()

	if !b.terminalize(id, InteractionStateCanceled) || respond == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), providerCancellationTimeout)
	defer cancel()
	_ = respond(ctx, providers.InteractionResponse{Decision: -1, Cancel: true})
}

func (b *interactionBroker) respond(ctx context.Context, response InteractionResponse) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	providerResponse, respond, providerCtx, cancel, err := b.validateAndClaim(ctx, response)
	if err != nil {
		return err
	}
	defer cancel()
	if err := respond(providerCtx, providerResponse); err != nil {
		if errors.Is(err, providers.ErrInteractionClosed) {
			b.terminalize(response.ID, InteractionStateCanceled)
			return ErrInteractionClosed
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			if !b.terminalize(response.ID, InteractionStateCanceled) {
				return ErrInteractionClosed
			}
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			if errors.Is(providerCtx.Err(), context.DeadlineExceeded) {
				return ErrInteractionClosed
			}
			if providerErr := providerCtx.Err(); providerErr != nil {
				return providerErr
			}
			return err
		}
		if !b.terminalize(response.ID, InteractionStateFailed) {
			return ErrInteractionClosed
		}
		return fmt.Errorf("respond to provider interaction: %w", err)
	}
	state := InteractionStateResolved
	if response.Cancel {
		state = InteractionStateCanceled
	}
	if !b.terminalize(response.ID, state) {
		return ErrInteractionClosed
	}
	return nil
}

func (b *interactionBroker) validateAndClaim(ctx context.Context, response InteractionResponse) (providers.InteractionResponse, func(context.Context, providers.InteractionResponse) error, context.Context, context.CancelFunc, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	entry, ok := b.entries[response.ID]
	if !ok {
		return providers.InteractionResponse{}, nil, nil, nil, ErrInteractionUnknown
	}
	if entry.terminal || entry.responding {
		return providers.InteractionResponse{}, nil, nil, nil, ErrInteractionClosed
	}
	providerResponse, err := validateInteractionResponse(entry, response)
	if err != nil {
		return providers.InteractionResponse{}, nil, nil, nil, err
	}
	if entry.request.Validate != nil {
		if err := entry.request.Validate(providerResponse); err != nil {
			return providers.InteractionResponse{}, nil, nil, nil, fmt.Errorf("%w: %v", ErrInteractionInvalidResponse, err)
		}
	}
	var providerCtx context.Context
	var cancel context.CancelFunc
	if !entry.event.Deadline.IsZero() {
		providerCtx, cancel = context.WithDeadline(ctx, entry.event.Deadline)
	} else {
		providerCtx, cancel = context.WithCancel(ctx)
	}
	entry.responding = true
	entry.respondCancel = cancel
	return providerResponse, entry.request.Respond, providerCtx, cancel, nil
}

func validateInteractionResponse(entry *interactionEntry, response InteractionResponse) (providers.InteractionResponse, error) {
	invalid := func(reason string) (providers.InteractionResponse, error) {
		return providers.InteractionResponse{}, fmt.Errorf("%w: %s", ErrInteractionInvalidResponse, reason)
	}
	if response.Cancel {
		if response.DecisionID != "" || len(response.Answers) != 0 {
			return invalid("cancel cannot include a decision or answers")
		}
		return providers.InteractionResponse{Decision: -1, Cancel: true}, nil
	}

	result := providers.InteractionResponse{Decision: -1}
	if len(entry.event.Decisions) > 0 {
		decision, ok := entry.decisions[response.DecisionID]
		if !ok {
			return invalid("missing or unknown decision")
		}
		result.Decision = decision
	} else if response.DecisionID != "" {
		return invalid("interaction does not accept a decision")
	}

	answers := make(map[int]InteractionAnswer, len(response.Answers))
	for _, answer := range response.Answers {
		question, ok := entry.questions[answer.QuestionID]
		if !ok {
			return invalid("answer references an unknown question")
		}
		if _, duplicate := answers[question]; duplicate {
			return invalid("question was answered more than once")
		}
		answers[question] = answer
	}
	for questionIndex, question := range entry.event.Questions {
		answer, answered := answers[questionIndex]
		if !answered {
			if question.Required {
				return invalid("required question is unanswered")
			}
			continue
		}
		providerAnswer, err := normalizeInteractionAnswer(questionIndex, question, entry.options[questionIndex], answer)
		if err != nil {
			return invalid(err.Error())
		}
		result.Answers = append(result.Answers, providerAnswer)
	}
	return result, nil
}

func normalizeInteractionAnswer(questionIndex int, question InteractionQuestion, options map[string]int, answer InteractionAnswer) (providers.InteractionAnswer, error) {
	result := providers.InteractionAnswer{Question: questionIndex}
	switch question.Kind {
	case InteractionQuestionText, InteractionQuestionSecret, InteractionQuestionEditor:
		if len(answer.Values) != 1 || (question.Required && answer.Values[0] == "") {
			return result, errors.New("text question requires one value")
		}
		result.Values = append([]string(nil), answer.Values...)
	case InteractionQuestionConfirm:
		if len(answer.Values) != 1 {
			return result, errors.New("confirmation requires one value")
		}
		if _, err := strconv.ParseBool(answer.Values[0]); err != nil {
			return result, errors.New("confirmation value must be true or false")
		}
		result.Values = append([]string(nil), answer.Values...)
	case InteractionQuestionSelect, InteractionQuestionMultiSelect:
		if question.Kind == InteractionQuestionSelect && len(answer.Values) != 1 {
			return result, errors.New("selection requires one option")
		}
		if question.Required && len(answer.Values) == 0 {
			return result, errors.New("required selection is empty")
		}
		seen := make(map[int]struct{}, len(answer.Values))
		for _, id := range answer.Values {
			option, ok := options[id]
			if !ok {
				return result, errors.New("selection contains an unknown option")
			}
			if _, duplicate := seen[option]; duplicate {
				return result, errors.New("selection contains a duplicate option")
			}
			seen[option] = struct{}{}
			result.Options = append(result.Options, option)
		}
	default:
		return result, errors.New("question kind is unsupported")
	}
	return result, nil
}

func (b *interactionBroker) terminalize(id string, state InteractionState) bool {
	b.mu.Lock()
	entry := b.entries[id]
	if entry == nil || entry.terminal {
		b.mu.Unlock()
		return false
	}
	b.publishWG.Add(1)
	entry.terminal = true
	entry.responding = false
	respondCancel := entry.respondCancel
	entry.respondCancel = nil
	deadlineStopped := false
	if entry.deadline != nil {
		deadlineStopped = entry.deadline.Stop()
	}
	event := cloneInteractionEvent(entry.event)
	event.State = state
	event.Time = time.Now()
	b.mu.Unlock()
	defer b.publishWG.Done()
	if respondCancel != nil {
		respondCancel()
	}
	if deadlineStopped {
		b.deadlineWG.Done()
	}

	b.conversation.appendInteractionEvent(event)
	return true
}

func (b *interactionBroker) close() {
	b.mu.Lock()
	if b.closed {
		done := b.closeDone
		b.mu.Unlock()
		<-done
		return
	}
	b.closed = true
	b.mu.Unlock()

	b.registerWG.Wait()
	b.mu.Lock()
	ids := append([]string(nil), b.order...)
	b.mu.Unlock()
	for _, id := range ids {
		b.terminalize(id, InteractionStateCanceled)
	}
	b.deadlineWG.Wait()
	b.publishWG.Wait()
	close(b.closeDone)
}

func (r *Conversation) appendInteractionEvent(event InteractionEvent) {
	r.streamMu.Lock()
	defer r.streamMu.Unlock()
	r.appendStreamLocked(cloneInteractionEvent(event))
}

func cloneInteractionEvent(event InteractionEvent) InteractionEvent {
	event.Decisions = append([]InteractionDecision(nil), event.Decisions...)
	event.Questions = append([]InteractionQuestion(nil), event.Questions...)
	for index := range event.Questions {
		event.Questions[index].Options = append([]InteractionOption(nil), event.Questions[index].Options...)
	}
	return event
}

func cloneStreamEvent(event StreamEvent) StreamEvent {
	if interaction, ok := event.(InteractionEvent); ok {
		return cloneInteractionEvent(interaction)
	}
	return event
}

type brokerInteractionHandle struct {
	broker *interactionBroker
	id     string
}

func (h brokerInteractionHandle) Resolve()   { h.broker.terminalize(h.id, InteractionStateResolved) }
func (h brokerInteractionHandle) Cancel()    { h.broker.terminalize(h.id, InteractionStateCanceled) }
func (h brokerInteractionHandle) Fail(error) { h.broker.terminalize(h.id, InteractionStateFailed) }

type closedInteractionHandle struct{}

func (closedInteractionHandle) Resolve()   {}
func (closedInteractionHandle) Cancel()    {}
func (closedInteractionHandle) Fail(error) {}

func validateInteractionMode(mode InteractionMode, provider Provider, native bool) error {
	switch mode {
	case InteractionDeny:
		return nil
	case InteractionRelay:
		if native && (provider == Pi || provider == Codex || provider == Claude) {
			return nil
		}
		return fmt.Errorf("%w: provider %q", ErrInteractionUnsupported, provider)
	default:
		return fmt.Errorf("%w: mode %q", ErrInteractionUnsupported, mode)
	}
}
