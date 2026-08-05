package a3

import (
	"context"
	"errors"
	"fmt"
)

var (
	// ErrInteractionUnknown identifies a reply for an unknown or expired
	// interaction ID.
	ErrInteractionUnknown = errors.New("a3: interaction unknown")
	// ErrInteractionCompleted identifies a reply to an interaction that is
	// already being answered or has completed.
	ErrInteractionCompleted = errors.New("a3: interaction completed")
	// ErrInteractionInvalid identifies a response whose shape is not accepted by
	// the interaction prompt.
	ErrInteractionInvalid = errors.New("a3: interaction response invalid")
	// ErrInteractionTransport identifies a provider transport or protocol failure
	// while sending a response.
	ErrInteractionTransport = errors.New("a3: interaction transport failure")
)

// InteractionUnknownError reports a reply for an unknown or expired
// interaction ID.
type InteractionUnknownError struct {
	// ID is the interaction ID supplied by the caller.
	ID string
}

// Error returns a sanitized description that contains no response material.
func (e *InteractionUnknownError) Error() string {
	return fmt.Sprintf("%v: %q", ErrInteractionUnknown, e.ID)
}

// Unwrap makes InteractionUnknownError compatible with ErrInteractionUnknown.
func (e *InteractionUnknownError) Unwrap() error { return ErrInteractionUnknown }

// InteractionCompletedError reports a reply to an interaction that is already
// being answered or has completed.
type InteractionCompletedError struct {
	// ID is the interaction ID supplied by the caller.
	ID string
}

// Error returns a sanitized description that contains no response material.
func (e *InteractionCompletedError) Error() string {
	return fmt.Sprintf("%v: %q", ErrInteractionCompleted, e.ID)
}

// Unwrap makes InteractionCompletedError compatible with
// ErrInteractionCompleted.
func (e *InteractionCompletedError) Unwrap() error { return ErrInteractionCompleted }

// InteractionInvalidError reports why a response shape is invalid for an
// interaction.
type InteractionInvalidError struct {
	// ID is the interaction ID supplied by the caller.
	ID string
	// Reason is a sanitized response-shape category and never contains response
	// values.
	Reason string
}

// Error returns a sanitized description that contains no response material.
func (e *InteractionInvalidError) Error() string {
	if e.Reason == "" {
		return fmt.Sprintf("%v: %q", ErrInteractionInvalid, e.ID)
	}
	return fmt.Sprintf("%v: %q: %s", ErrInteractionInvalid, e.ID, e.Reason)
}

// Unwrap makes InteractionInvalidError compatible with ErrInteractionInvalid.
func (e *InteractionInvalidError) Unwrap() error { return ErrInteractionInvalid }

// InteractionTransportError reports that a validated response could not be
// delivered to the provider. It deliberately does not retain or unwrap the
// provider error because native errors can echo secret response material.
type InteractionTransportError struct {
	// ID identifies the interaction whose response could not be delivered.
	ID string
}

// Error returns a sanitized description that contains no response material.
func (e *InteractionTransportError) Error() string {
	return fmt.Sprintf("%v: %q", ErrInteractionTransport, e.ID)
}

// Unwrap makes InteractionTransportError compatible with
// ErrInteractionTransport.
func (e *InteractionTransportError) Unwrap() error { return ErrInteractionTransport }

type providerInteraction struct {
	Event    InteractionEvent
	Reply    func(context.Context, InteractionResponse) error
	Canceled <-chan struct{}
}

type interactionOwner uint8

const (
	interactionOwnerStream interactionOwner = iota
	interactionOwnerHandler
	interactionOwnerWait
)

type interactionPhase uint8

const (
	interactionPhaseRunning interactionPhase = iota
	interactionPhaseReplying
	interactionPhaseTerminal
	interactionPhaseExpired
)

type conversationInteraction struct {
	event        InteractionEvent
	reply        func(context.Context, InteractionResponse) error
	canceled     <-chan struct{}
	owner        interactionOwner
	phase        interactionPhase
	journalIndex int
	cancel       context.CancelFunc
	done         chan struct{}
}

type streamDeliveryOperation func() string

func (r *Conversation) handleProviderInteraction(interaction providerInteraction) {
	interaction.Event = cloneInteractionEvent(interaction.Event)
	interaction.Event.Status = StatusRunning
	interaction.Event.Response = nil
	r.deliverStreamOperation(func() string {
		return r.beginProviderInteraction(interaction)
	})
}

// InteractionReply completes the identified running stream-owned interaction
// exactly once. A non-nil error means the reply was not accepted as a
// successful completion. Lookup and validation failures send nothing to the
// provider and leave a still-valid interaction running when retry is possible;
// transport failures settle it as failed. An already-canceled ctx is returned
// directly. Other errors match
// ErrInteractionUnknown, ErrInteractionCompleted, ErrInteractionInvalid, or
// ErrInteractionTransport and never expose response material.
func (r *Conversation) InteractionReply(ctx context.Context, id string, response InteractionResponse) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	response = cloneInteractionResponse(response)
	replyCtx, cancel := r.interactionReplyContext(ctx)
	r.interactionMu.Lock()
	record, ok := r.interactions[id]
	if !ok || record.owner != interactionOwnerStream {
		r.interactionMu.Unlock()
		cancel()
		return &InteractionUnknownError{ID: id}
	}
	if record.phase == interactionPhaseExpired {
		r.interactionMu.Unlock()
		cancel()
		return &InteractionUnknownError{ID: id}
	}
	if interactionCancellationReady(record.canceled) {
		r.interactionMu.Unlock()
		cancel()
		r.expireInteraction(record)
		return &InteractionUnknownError{ID: id}
	}
	if record.phase != interactionPhaseRunning {
		r.interactionMu.Unlock()
		cancel()
		return &InteractionCompletedError{ID: id}
	}
	if r.interactionsClosed {
		r.interactionMu.Unlock()
		cancel()
		return &InteractionCompletedError{ID: id}
	}
	if reason := validateInteractionResponse(record.event, response); reason != "" {
		r.interactionMu.Unlock()
		cancel()
		return &InteractionInvalidError{ID: id, Reason: reason}
	}
	record.phase = interactionPhaseReplying
	record.cancel = cancel
	r.interactionMu.Unlock()

	safeResponse := cloneInteractionResponse(response)
	err := sendInteractionReply(replyCtx, record.reply, response)
	cancel()
	if err != nil {
		if interactionCancellationReady(record.canceled) {
			r.expireInteraction(record)
			return &InteractionUnknownError{ID: id}
		}
		if r.interactionShutdownStarted() {
			r.finishInteraction(record, StatusStopped, nil)
			return &InteractionCompletedError{ID: id}
		}
		r.finishInteraction(record, StatusFailed, nil)
		return &InteractionTransportError{ID: id}
	}
	status := StatusCompleted
	if response.Cancel {
		status = StatusStopped
	}
	r.finishInteraction(record, status, &safeResponse)
	return nil
}

func (r *Conversation) beginProviderInteraction(interaction providerInteraction) string {
	event := interaction.Event
	if event.ID == "" {
		r.setProtocolError(errors.New("provider interaction is missing an id"))
		return ""
	}

	r.interactionMu.Lock()
	if r.interactions == nil {
		r.interactions = make(map[string]*conversationInteraction)
	}
	if _, exists := r.interactions[event.ID]; exists {
		r.interactionMu.Unlock()
		r.setProtocolError(fmt.Errorf("provider interaction id %q was reused", event.ID))
		return ""
	}
	if r.interactionsClosed {
		r.interactionMu.Unlock()
		event.Status = StatusStopped
		r.appendInteractionStreamEvent(event)
		r.cancelLateProviderInteraction(interaction)
		return ""
	}

	owner := interactionOwnerStream
	handler := r.interactionHandler
	if handler != nil {
		owner = interactionOwnerHandler
	} else if r.waitOwnsInteractions {
		owner = interactionOwnerWait
	}
	record := &conversationInteraction{
		event:        event,
		reply:        interaction.Reply,
		canceled:     interaction.Canceled,
		owner:        owner,
		phase:        interactionPhaseRunning,
		journalIndex: -1,
		done:         make(chan struct{}),
	}
	r.interactions[event.ID] = record
	if interactionCancellationReady(interaction.Canceled) {
		record.phase = interactionPhaseExpired
		event.Status = StatusStopped
		record.event = event
		close(record.done)
		r.interactionMu.Unlock()
		r.appendInteractionStreamEvent(event)
		return ""
	}
	if owner == interactionOwnerStream {
		record.journalIndex = r.appendInteractionStreamEvent(event)
		r.interactionMu.Unlock()
		r.watchProviderInteractionCancellation(record, interaction.Canceled)
		return ""
	}

	handlerCtx, cancel := context.WithCancel(r.runCtx)
	record.cancel = cancel
	r.interactionMu.Unlock()
	r.watchProviderInteractionCancellation(record, interaction.Canceled)
	if owner == interactionOwnerHandler {
		go r.runInteractionHandler(handlerCtx, record, handler)
	} else {
		go r.runUnattendedInteraction(handlerCtx, record)
	}
	return event.ID
}

func (r *Conversation) cancelLateProviderInteraction(interaction providerInteraction) {
	if interactionCancellationReady(interaction.Canceled) {
		return
	}
	go func() {
		err := sendInteractionReply(context.Background(), interaction.Reply, InteractionResponse{Cancel: true})
		if err != nil && !interactionCancellationReady(interaction.Canceled) {
			r.setProtocolError(errors.New("cancel provider interaction during shutdown: transport failure"))
		}
	}()
}

func (r *Conversation) watchProviderInteractionCancellation(record *conversationInteraction, canceled <-chan struct{}) {
	if canceled == nil {
		return
	}
	go func() {
		select {
		case <-canceled:
			r.expireInteraction(record)
		case <-record.done:
		case <-r.runCtx.Done():
		}
	}()
}

func interactionCancellationReady(canceled <-chan struct{}) bool {
	if canceled == nil {
		return false
	}
	select {
	case <-canceled:
		return true
	default:
		return false
	}
}

func (r *Conversation) runInteractionHandler(ctx context.Context, record *conversationInteraction, handler InteractionHandler) {
	response, handlerErr := callInteractionHandler(handler, ctx, cloneInteractionEvent(record.event))
	response = cloneInteractionResponse(response)
	status := StatusCompleted
	providerResponse := response
	publicResponse := &response
	if handlerErr != nil {
		status = StatusFailed
		providerResponse = InteractionResponse{Cancel: true}
		publicResponse = nil
	} else if reason := validateInteractionResponse(record.event, response); reason != "" {
		status = StatusFailed
		providerResponse = InteractionResponse{Cancel: true}
		publicResponse = nil
	} else if response.Cancel {
		status = StatusStopped
	}

	if !r.claimInteractionReply(record) {
		return
	}
	if err := sendInteractionReply(ctx, record.reply, providerResponse); err != nil {
		if interactionCancellationReady(record.canceled) {
			r.expireInteraction(record)
			return
		}
		if r.interactionShutdownStarted() {
			status = StatusStopped
		} else {
			status = StatusFailed
		}
		publicResponse = nil
	}
	r.finishInteraction(record, status, publicResponse)
}

func (r *Conversation) runUnattendedInteraction(ctx context.Context, record *conversationInteraction) {
	if !r.claimInteractionReply(record) {
		return
	}
	r.sendUnattendedInteraction(ctx, record)
}

func (r *Conversation) sendUnattendedInteraction(ctx context.Context, record *conversationInteraction) {
	status := StatusStopped
	response := InteractionResponse{Cancel: true}
	publicResponse := &response
	replyCtx, cancel := r.interactionReplyContext(ctx)
	r.interactionMu.Lock()
	if record.phase != interactionPhaseReplying {
		r.interactionMu.Unlock()
		cancel()
		return
	}
	if interactionCancellationReady(record.canceled) {
		r.interactionMu.Unlock()
		cancel()
		r.expireInteraction(record)
		return
	}
	record.cancel = cancel
	r.interactionMu.Unlock()
	if err := sendInteractionReply(replyCtx, record.reply, response); err != nil {
		if interactionCancellationReady(record.canceled) {
			cancel()
			r.expireInteraction(record)
			return
		}
		if !r.interactionShutdownStarted() {
			status = StatusFailed
		}
		publicResponse = nil
	}
	cancel()
	r.finishInteraction(record, status, publicResponse)
}

func (r *Conversation) claimInteractionReply(record *conversationInteraction) bool {
	r.interactionMu.Lock()
	if r.interactionsClosed || record.phase != interactionPhaseRunning {
		r.interactionMu.Unlock()
		return false
	}
	if interactionCancellationReady(record.canceled) {
		r.interactionMu.Unlock()
		r.expireInteraction(record)
		return false
	}
	record.phase = interactionPhaseReplying
	r.interactionMu.Unlock()
	return true
}

func (r *Conversation) interactionShutdownStarted() bool {
	r.interactionMu.Lock()
	defer r.interactionMu.Unlock()
	return r.interactionsClosed
}

func (r *Conversation) finishInteraction(record *conversationInteraction, status Status, response *InteractionResponse) bool {
	return r.settleInteraction(record, status, response, interactionPhaseTerminal)
}

func (r *Conversation) expireInteraction(record *conversationInteraction) bool {
	return r.settleInteraction(record, StatusStopped, nil, interactionPhaseExpired)
}

func (r *Conversation) settleInteraction(record *conversationInteraction, status Status, response *InteractionResponse, phase interactionPhase) bool {
	r.interactionMu.Lock()
	if record.phase == interactionPhaseTerminal || record.phase == interactionPhaseExpired {
		r.interactionMu.Unlock()
		return false
	}
	record.phase = phase
	if record.cancel != nil {
		record.cancel()
	}
	if record.done != nil {
		close(record.done)
	}
	event := cloneInteractionEvent(record.event)
	event.Status = status
	if event.Secret || response == nil {
		event.Response = nil
	} else {
		cloned := cloneInteractionResponse(*response)
		event.Response = &cloned
	}
	record.event = event
	owner := record.owner
	journalIndex := record.journalIndex
	id := event.ID
	r.interactionMu.Unlock()

	if owner == interactionOwnerStream {
		r.replaceInteractionStreamEvent(journalIndex, event)
		return true
	}
	r.resumeStreamDelivery(id, func() {
		r.appendInteractionStreamEvent(event)
	})
	return true
}

func (r *Conversation) prepareInteractionWait() {
	if r.interactionHandler != nil {
		return
	}
	r.interactionMu.Lock()
	if r.streamRequested || r.waitOwnsInteractions {
		r.interactionMu.Unlock()
		return
	}
	r.waitOwnsInteractions = true
	var pending []*conversationInteraction
	var expired []*conversationInteraction
	for _, record := range r.interactions {
		if record.owner == interactionOwnerStream && record.phase == interactionPhaseRunning {
			if interactionCancellationReady(record.canceled) {
				expired = append(expired, record)
				continue
			}
			record.phase = interactionPhaseReplying
			pending = append(pending, record)
		}
	}
	r.interactionMu.Unlock()
	for _, record := range expired {
		r.expireInteraction(record)
	}
	for _, record := range pending {
		go r.sendUnattendedInteraction(r.runCtx, record)
	}
}

func (r *Conversation) claimInteractionStream() {
	r.interactionMu.Lock()
	r.streamRequested = true
	r.interactionMu.Unlock()
}

func (r *Conversation) stopInteractions() {
	r.settleInteractions(true)
}

func (r *Conversation) cancelInteractions() {
	r.settleInteractions(false)
}

func (r *Conversation) settleInteractions(force bool) {
	r.interactionMu.Lock()
	if r.interactionsClosed && !force {
		r.interactionMu.Unlock()
		return
	}
	r.interactionsClosed = true
	pending := make([]*conversationInteraction, 0, len(r.interactions))
	var canceling []context.CancelFunc
	for _, record := range r.interactions {
		switch record.phase {
		case interactionPhaseRunning:
			pending = append(pending, record)
		case interactionPhaseReplying:
			if record.cancel != nil {
				canceling = append(canceling, record.cancel)
			}
			pending = append(pending, record)
		}
	}
	r.interactionMu.Unlock()
	for _, cancel := range canceling {
		cancel()
	}
	for _, record := range pending {
		r.finishInteraction(record, StatusStopped, nil)
	}
}

func (r *Conversation) interactionReplyContext(ctx context.Context) (context.Context, context.CancelFunc) {
	parent := r.runCtx
	if parent == nil {
		parent = context.Background()
	}
	replyCtx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(ctx, cancel)
	return replyCtx, func() {
		stop()
		cancel()
	}
}

func (r *Conversation) deliverStreamOperation(operation streamDeliveryOperation) {
	r.deliveryMu.Lock()
	if r.deliveryBlockID != "" {
		r.deliveryQueue = append(r.deliveryQueue, operation)
		r.deliveryMu.Unlock()
		return
	}
	r.deliveryBlockID = operation()
	r.deliveryMu.Unlock()
}

func (r *Conversation) resumeStreamDelivery(id string, terminal func()) {
	r.deliveryMu.Lock()
	if r.deliveryBlockID != id {
		r.deliveryMu.Unlock()
		return
	}
	terminal()
	r.deliveryBlockID = ""
	for len(r.deliveryQueue) > 0 {
		operation := r.deliveryQueue[0]
		r.deliveryQueue = r.deliveryQueue[1:]
		if blockedBy := operation(); blockedBy != "" {
			r.deliveryBlockID = blockedBy
			r.deliveryMu.Unlock()
			return
		}
	}
	r.deliveryMu.Unlock()
}

func (r *Conversation) appendInteractionStreamEvent(event InteractionEvent) int {
	r.streamMu.Lock()
	defer r.streamMu.Unlock()
	if r.streamClosed {
		return -1
	}
	index := len(r.streamEvents)
	r.appendStreamLocked(cloneInteractionEvent(event))
	return index
}

func (r *Conversation) replaceInteractionStreamEvent(index int, event InteractionEvent) {
	if index < 0 {
		return
	}
	r.streamMu.Lock()
	defer r.streamMu.Unlock()
	if index >= len(r.streamEvents) {
		return
	}
	if previous, ok := r.streamEvents[index].(InteractionEvent); !ok || previous.ID != event.ID {
		return
	}
	r.streamEvents[index] = cloneInteractionEvent(event)
}

func validateInteractionResponse(event InteractionEvent, response InteractionResponse) string {
	if response.Cancel {
		if response.Text != "" || len(response.ChoiceIDs) != 0 {
			return "cancellation cannot include text or choices"
		}
		return ""
	}
	if response.Text != "" && len(response.ChoiceIDs) != 0 {
		return "text and choices are mutually exclusive"
	}
	if response.Text != "" && !event.AllowText {
		return "text is not allowed"
	}
	if !event.Multiple && len(response.ChoiceIDs) > 1 {
		return "multiple choices are not allowed"
	}
	choices := make(map[string]struct{}, len(event.Choices))
	for _, choice := range event.Choices {
		choices[choice.ID] = struct{}{}
	}
	selected := make(map[string]struct{}, len(response.ChoiceIDs))
	for _, id := range response.ChoiceIDs {
		if _, duplicate := selected[id]; duplicate {
			return "duplicate choice"
		}
		selected[id] = struct{}{}
		if _, offered := choices[id]; !offered {
			return "choice was not offered"
		}
	}
	if response.Text == "" && len(response.ChoiceIDs) == 0 {
		return "response is empty"
	}
	return ""
}

func sendInteractionReply(ctx context.Context, reply func(context.Context, InteractionResponse) error, response InteractionResponse) error {
	if reply == nil {
		return errors.New("provider interaction reply transport is unavailable")
	}
	return reply(ctx, cloneInteractionResponse(response))
}

func callInteractionHandler(handler InteractionHandler, ctx context.Context, event InteractionEvent) (response InteractionResponse, err error) {
	defer func() {
		if recover() != nil {
			response = InteractionResponse{}
			err = errors.New("interaction handler failed")
		}
	}()
	return handler(ctx, cloneInteractionEvent(event))
}

func cloneInteractionEvent(event InteractionEvent) InteractionEvent {
	event.Choices = append([]InteractionChoice(nil), event.Choices...)
	if event.Response != nil {
		response := cloneInteractionResponse(*event.Response)
		event.Response = &response
	}
	return event
}

func cloneInteractionResponse(response InteractionResponse) InteractionResponse {
	response.ChoiceIDs = append([]string(nil), response.ChoiceIDs...)
	return response
}
