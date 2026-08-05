package aiui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"sync"

	"github.com/grafana/a3"
)

var (
	// ErrSessionBusy reports an overlapping Serve call for one Session.
	ErrSessionBusy = errors.New("ai-ui: session is already serving")
	// ErrSessionComplete reports a Serve call after the conversation settled.
	ErrSessionComplete = errors.New("ai-ui: session is complete")
)

// SliceResult describes whether one HTTP slice paused for an interaction or
// observed final conversation completion. Result is meaningful when Complete
// is true. Applications should retain the Session while Complete is false and
// delete it from their authenticated registry only after Complete is true.
type SliceResult struct {
	// Complete reports that the conversation settled during this slice.
	Complete bool
	// Result is the settled a3 result when Complete is true.
	Result a3.Result
}

// Session owns one native a3 conversation across multiple AI SDK HTTP
// requests. Applications own Session storage, authentication, expiry, and
// cleanup; this package does not keep a global registry.
type Session struct {
	conversation  sessionConversation
	options       ChatOptions
	initialPrompt string

	mu            sync.Mutex
	chatID        string
	userMessageID string
	cursor        int
	pending       *pendingInteraction
	resuming      *retryInteraction
	draining      *retryInteraction
	serving       bool
	started       bool
	initialSlice  bool
	complete      bool
}

type sessionConversation interface {
	ID() string
	Stream(context.Context) <-chan a3.StreamEvent
	RespondInteraction(context.Context, a3.InteractionResponse) error
	Wait(context.Context) (a3.Result, error)
	Stop(context.Context, bool) error
}

type pendingInteraction struct {
	event      a3.InteractionEvent
	input      interactionInput
	toolName   string
	approvalID string
}

type retryInteraction struct {
	interaction pendingInteraction
	response    a3.InteractionResponse
	secret      bool
}

type servePreparation struct {
	response  a3.InteractionResponse
	retry     retryInteraction
	pendingID string
	respond   bool
}

// StartSession starts an application-owned conversation. The supplied context
// must be live when startup begins; the conversation is then detached from its
// cancellation, and Serve and Stop own their respective operation lifetimes.
func StartSession(ctx context.Context, client *a3.Client, request a3.Request, options ChatOptions) (*Session, error) {
	if err := validateOptions(options); err != nil {
		return nil, err
	}
	if client == nil {
		return nil, errors.New("ai-ui: nil A3 client")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	conversation, err := client.Start(context.WithoutCancel(ctx), request)
	if err != nil {
		return nil, err
	}
	return newSession(conversation, request.Prompt, options), nil
}

func newSession(conversation sessionConversation, initialPrompt string, options ChatOptions) *Session {
	if options.MessageID == "" {
		options.MessageID = conversation.ID()
	}
	if options.TextPartID == "" {
		options.TextPartID = options.MessageID + "-text"
	}
	return &Session{
		conversation: conversation, options: options, initialPrompt: initialPrompt,
	}
}

// Serve writes one AI SDK SSE slice. A pending interaction ends the slice with
// finishReason "tool-calls". The next call must contain the exact response for
// that pending interaction before the conversation can continue.
func (s *Session) Serve(ctx context.Context, w http.ResponseWriter, message Message) (SliceResult, error) {
	if s == nil || s.conversation == nil {
		return SliceResult{}, errors.New("ai-ui: nil session")
	}
	if _, ok := w.(http.Flusher); !ok {
		return SliceResult{}, errStreamingUnsupported
	}
	if ctx == nil {
		ctx = context.Background()
	}

	preparation, err := s.prepareServe(message)
	if err != nil {
		return SliceResult{}, err
	}
	// A continuation can contain ephemeral secret answers. Session never keeps
	// Message history, and this local copy is released before the potentially
	// long-running stream subscription begins.
	message = Message{}
	defer s.finishServe()

	if preparation.respond {
		response := preparation.response
		preparation.response = a3.InteractionResponse{}
		respondErr := s.conversation.RespondInteraction(ctx, response)
		response = a3.InteractionResponse{}
		if respondErr != nil {
			if errors.Is(respondErr, a3.ErrInteractionClosed) {
				s.mu.Lock()
				if s.pending != nil && s.pending.event.ID == preparation.pendingID {
					s.pending = nil
					draining := preparation.retry
					s.draining = &draining
				}
				s.mu.Unlock()
			}
			return SliceResult{}, respondErr
		}
		s.mu.Lock()
		if s.pending != nil && s.pending.event.ID == preparation.pendingID {
			s.pending = nil
			resuming := preparation.retry
			s.resuming = &resuming
			s.draining = nil
		}
		s.mu.Unlock()
	}

	projector, err := newProjector(w, s.options)
	if err != nil {
		return SliceResult{}, err
	}
	streamCtx, stopStream := context.WithCancel(context.Background())
	defer stopStream()
	stream := s.conversation.Stream(streamCtx)

	s.mu.Lock()
	cursor := s.cursor
	s.mu.Unlock()
	seen := 0
	for {
		select {
		case <-ctx.Done():
			stopStream()
			return s.abortSlice(projector, ctx.Err())
		default:
		}

		select {
		case <-ctx.Done():
			stopStream()
			return s.abortSlice(projector, ctx.Err())
		case event, ok := <-stream:
			if !ok {
				if err := ctx.Err(); err != nil {
					return s.abortSlice(projector, err)
				}
				result, waitErr := s.conversation.Wait(context.Background())
				_, _, projectErr := projector.project(Finish(result, waitErr))
				s.mu.Lock()
				s.complete = true
				s.initialSlice = false
				s.resuming = nil
				s.draining = nil
				s.mu.Unlock()
				return SliceResult{Complete: true, Result: result}, projectErr
			}
			if seen < cursor {
				seen++
				continue
			}

			interaction, pending := event.(a3.InteractionEvent)
			if pending && interaction.State == a3.InteractionStatePending {
				pending := newPendingInteraction(interaction)
				if err := projector.pauseForInteraction(pending); err != nil {
					return SliceResult{}, errors.Join(ErrAborted, err)
				}
				s.mu.Lock()
				s.cursor++
				s.pending = &pending
				s.initialSlice = false
				s.resuming = nil
				s.draining = nil
				s.mu.Unlock()
				return SliceResult{}, nil
			}

			_, _, projectErr := projector.project(Event(event))
			if projectErr != nil {
				return SliceResult{}, errors.Join(ErrAborted, projectErr, projector.abort("stream projection failed"))
			}
			seen++
			s.mu.Lock()
			s.cursor++
			s.mu.Unlock()
		}
	}
}

func (s *Session) abortSlice(projector *projector, cause error) (SliceResult, error) {
	writeErr := projector.abort("request cancelled")
	if s.options.DisconnectPolicy != CancelConversation {
		return SliceResult{}, errors.Join(ErrAborted, cause, writeErr)
	}
	result, settleErr := settleConversation(s.conversation, s.options)
	s.mu.Lock()
	s.complete = true
	s.initialSlice = false
	s.resuming = nil
	s.draining = nil
	s.mu.Unlock()
	return SliceResult{Complete: true, Result: result}, errors.Join(ErrAborted, cause, writeErr, settleErr)
}

// Stop gracefully stops the underlying conversation. Subsequent Serve retries
// can reconcile a pending interaction and project terminal completion.
func (s *Session) Stop(ctx context.Context) error {
	if s == nil || s.conversation == nil {
		return errors.New("ai-ui: nil session")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return s.conversation.Stop(ctx, false)
}

func (s *Session) prepareServe(message Message) (servePreparation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.serving {
		return servePreparation{}, ErrSessionBusy
	}
	if s.complete {
		return servePreparation{}, ErrSessionComplete
	}

	var preparation servePreparation
	var err error
	if !s.started {
		err = s.validateInitialMessage(message)
		if err == nil {
			user, _ := message.userMessage()
			s.chatID = message.ChatID()
			s.userMessageID = user.ID
			s.started = true
			s.initialSlice = true
		}
	} else if s.pending != nil {
		preparation.response, err = s.validateContinuation(message, *s.pending)
		if err == nil {
			preparation.respond = true
			preparation.pendingID = s.pending.event.ID
			preparation.retry = newRetryInteraction(*s.pending, preparation.response)
		}
	} else if s.resuming != nil {
		err = s.validateSliceRetry(message, *s.resuming)
	} else if s.draining != nil {
		err = s.validateSliceRetry(message, *s.draining)
	} else if s.initialSlice {
		err = s.validateInitialMessage(message)
		if err == nil {
			user, _ := message.userMessage()
			if message.ChatID() != s.chatID || user.ID != s.userMessageID {
				err = invalidSessionMessage("initial retry does not match the session")
			}
		}
	} else {
		err = invalidSessionMessage("session has no pending interaction")
	}
	if err != nil {
		return servePreparation{}, err
	}
	s.serving = true
	return preparation, nil
}

func (s *Session) finishServe() {
	s.mu.Lock()
	s.serving = false
	s.mu.Unlock()
}

func (s *Session) validateInitialMessage(message Message) error {
	if message.Trigger() != "submit-message" {
		return invalidSessionMessage("initial request has invalid trigger")
	}
	last, ok := message.lastMessage()
	if !ok || last.Role != "user" {
		return invalidSessionMessage("initial request does not end with a user message")
	}
	if message.messageID != "" && message.messageID != last.ID {
		return invalidSessionMessage("initial request has mismatched message id")
	}
	if message.UserText() != s.initialPrompt {
		return invalidSessionMessage("initial request does not match the session prompt")
	}
	if message.interactionResponse != nil {
		return invalidSessionMessage("initial request contains an interaction response")
	}
	return nil
}

func (s *Session) validateContinuation(message Message, pending pendingInteraction) (a3.InteractionResponse, error) {
	tool, err := s.validateContinuationTool(message, pending)
	if err != nil {
		return a3.InteractionResponse{}, err
	}
	if pending.approvalID != "" {
		return validateApprovalContinuation(message, tool, pending)
	}
	return validateDynamicContinuation(message, tool, pending)
}

func (s *Session) validateSliceRetry(message Message, retry retryInteraction) error {
	pending := retry.interaction
	tool, err := s.validateContinuationTool(message, pending)
	if err != nil {
		return err
	}
	if retry.secret {
		if tool.State != "output-available" || tool.Approval != nil ||
			!equalJSON(tool.Output, []byte(`{"redacted":true}`)) {
			return invalidSessionMessage("secret interaction retry is not redacted")
		}
		if message.interactionResponse != nil {
			return invalidSessionMessage("secret interaction retry repeated the secret response")
		}
		return nil
	}
	var response a3.InteractionResponse
	if pending.approvalID != "" {
		response, err = validateApprovalContinuation(message, tool, pending)
	} else {
		response, err = validateDynamicContinuation(message, tool, pending)
	}
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(response, retry.response) {
		return invalidSessionMessage("interaction retry changed the accepted response")
	}
	return nil
}

func (s *Session) validateContinuationTool(message Message, pending pendingInteraction) (messagePart, error) {
	if message.Trigger() != "submit-message" || message.ChatID() != s.chatID {
		return messagePart{}, invalidSessionMessage("continuation request does not match the session")
	}
	if message.messageID != s.options.MessageID {
		return messagePart{}, invalidSessionMessage("continuation request has mismatched message id")
	}
	user, ok := message.userMessage()
	if !ok || user.ID != s.userMessageID || message.UserText() != s.initialPrompt {
		return messagePart{}, invalidSessionMessage("continuation request changed the user message")
	}
	last, ok := message.lastMessage()
	if !ok || last.Role != "assistant" || last.ID != s.options.MessageID {
		return messagePart{}, invalidSessionMessage("continuation request has no matching assistant message")
	}

	var tool *messagePart
	for i := range last.Parts {
		part := &last.Parts[i]
		if part.Type != "dynamic-tool" || part.ToolCallID != pending.event.ID {
			continue
		}
		if tool != nil {
			return messagePart{}, invalidSessionMessage("continuation request repeats the pending tool")
		}
		tool = part
	}
	if tool == nil || tool.ToolName != pending.toolName || tool.Title != pending.event.Title {
		return messagePart{}, invalidSessionMessage("continuation request has no matching pending tool")
	}
	expectedInput, err := json.Marshal(pending.input)
	if err != nil || !equalJSON(tool.Input, expectedInput) {
		return messagePart{}, invalidSessionMessage("continuation request changed the pending tool input")
	}
	return *tool, nil
}

func validateApprovalContinuation(message Message, tool messagePart, pending pendingInteraction) (a3.InteractionResponse, error) {
	if tool.State != "approval-responded" || tool.Approval == nil ||
		tool.Approval.ID != pending.approvalID || tool.Approval.Approved == nil ||
		len(tool.Output) != 0 || message.interactionResponse != nil {
		return a3.InteractionResponse{}, invalidSessionMessage("continuation request has an invalid approval response")
	}
	effect := a3.InteractionDecisionDeny
	scope := a3.InteractionDecisionScope("")
	if *tool.Approval.Approved {
		effect = a3.InteractionDecisionAllow
		scope = a3.InteractionDecisionOnce
	}
	for _, decision := range pending.event.Decisions {
		if decision.Effect == effect && (scope == "" || decision.Scope == scope) {
			return a3.InteractionResponse{ID: pending.event.ID, DecisionID: decision.ID}, nil
		}
	}
	return a3.InteractionResponse{}, invalidSessionMessage("continuation approval has no matching decision")
}

func validateDynamicContinuation(message Message, tool messagePart, pending pendingInteraction) (a3.InteractionResponse, error) {
	if tool.State != "output-available" || tool.Approval != nil {
		return a3.InteractionResponse{}, invalidSessionMessage("continuation request has an invalid tool output")
	}
	var payload interactionOutputPayload
	if interactionHasSecret(pending.event) {
		if !equalJSON(tool.Output, []byte(`{"redacted":true}`)) || message.interactionResponse == nil {
			return a3.InteractionResponse{}, invalidSessionMessage("secret interaction response is not redacted")
		}
		if message.interactionResponse.InteractionID != pending.event.ID {
			return a3.InteractionResponse{}, invalidSessionMessage("secret interaction response has a mismatched id")
		}
		payload = message.interactionResponse.interactionOutputPayload
	} else {
		if message.interactionResponse != nil || !decodeStrictJSON(tool.Output, &payload) {
			return a3.InteractionResponse{}, invalidSessionMessage("continuation request has an invalid tool output")
		}
	}
	return payload.a3Response(pending.event.ID), nil
}

func (p interactionOutputPayload) a3Response(interactionID string) a3.InteractionResponse {
	answers := make([]a3.InteractionAnswer, 0, len(p.Answers))
	for _, answer := range p.Answers {
		answers = append(answers, a3.InteractionAnswer{
			QuestionID: answer.QuestionID,
			Values:     append([]string(nil), answer.Values...),
		})
	}
	return a3.InteractionResponse{
		ID: interactionID, DecisionID: p.DecisionID,
		Answers: answers, Cancel: p.Cancel,
	}
}

func (m Message) lastMessage() (uiMessage, bool) {
	if len(m.messages) == 0 {
		return uiMessage{}, false
	}
	return m.messages[len(m.messages)-1], true
}

func newPendingInteraction(event a3.InteractionEvent) pendingInteraction {
	pending := pendingInteraction{
		event: event, input: interactionInputFromEvent(event), toolName: interactionToolName,
	}
	if isBinaryApproval(event) {
		pending.toolName = approvalToolName
		pending.approvalID = event.ID + "-approval"
	}
	return pending
}

func newRetryInteraction(interaction pendingInteraction, response a3.InteractionResponse) retryInteraction {
	retry := retryInteraction{
		interaction: interaction,
		secret:      interactionHasSecret(interaction.event),
	}
	if retry.secret {
		return retry
	}
	retry.response = a3.InteractionResponse{
		ID: response.ID, DecisionID: response.DecisionID, Cancel: response.Cancel,
	}
	if response.Answers != nil {
		retry.response.Answers = make([]a3.InteractionAnswer, 0, len(response.Answers))
	}
	for _, answer := range response.Answers {
		retry.response.Answers = append(retry.response.Answers, a3.InteractionAnswer{
			QuestionID: answer.QuestionID,
			Values:     append([]string(nil), answer.Values...),
		})
	}
	return retry
}

func (p *projector) pauseForInteraction(pending pendingInteraction) error {
	if p.terminal {
		return errors.New("ai-ui: interaction received after terminal chunk")
	}
	if err := p.endText(); err != nil {
		return err
	}
	if err := p.write(toolInputAvailableChunk(
		pending.event.ID, pending.toolName, pending.event.Title, pending.input,
	)); err != nil {
		return err
	}
	if pending.approvalID != "" {
		if err := p.write(toolApprovalRequestChunk(pending.approvalID, pending.event.ID)); err != nil {
			return err
		}
	}
	if err := p.write(chunk{Type: chunkFinishStep}); err != nil {
		return err
	}
	if err := p.write(finishChunk("tool-calls", nil)); err != nil {
		return err
	}
	if err := p.writer.close(); err != nil {
		return err
	}
	p.terminal = true
	return nil
}

func interactionHasSecret(event a3.InteractionEvent) bool {
	for _, question := range event.Questions {
		if question.Kind == a3.InteractionQuestionSecret {
			return true
		}
	}
	return false
}

func equalJSON(left, right []byte) bool {
	var leftValue any
	var rightValue any
	if !decodeJSONValue(left, &leftValue) || !decodeJSONValue(right, &rightValue) {
		return false
	}
	return reflect.DeepEqual(leftValue, rightValue)
}

func decodeJSONValue(data []byte, value any) bool {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(value); err != nil {
		return false
	}
	return decoder.Decode(new(any)) == io.EOF
}

func decodeStrictJSON(data []byte, value any) bool {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return false
	}
	return decoder.Decode(new(any)) == io.EOF
}

func invalidSessionMessage(reason string) error {
	return fmt.Errorf("%w: %s", ErrInvalidMessage, reason)
}

var _ sessionConversation = (*a3.Conversation)(nil)
