package aiui

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// ErrInvalidMessage reports a malformed or unsupported UIMessage request.
var ErrInvalidMessage = errors.New("ai-ui: invalid message")

// Message is a validated request sent by Vercel's DefaultChatTransport.
// Its wire representation is private so this text-focused API does not expose
// every upstream UIMessage field as part of a3's compatibility promise.
type Message struct {
	chatID              string
	trigger             string
	messageID           string
	messages            []uiMessage
	interactionResponse *interactionResponsePayload
}

type chatRequest struct {
	ID        string          `json:"id"`
	Messages  []uiMessage     `json:"messages"`
	Trigger   string          `json:"trigger,omitempty"`
	MessageID string          `json:"messageId,omitempty"`
	A3        json.RawMessage `json:"a3,omitempty"`
}

type a3RequestPayload struct {
	InteractionResponse json.RawMessage `json:"interactionResponse,omitempty"`
}

type uiMessage struct {
	ID       string          `json:"id"`
	Role     string          `json:"role"`
	Metadata json.RawMessage `json:"metadata,omitempty"`
	Parts    []messagePart   `json:"parts"`
}

type messagePart struct {
	Type       string          `json:"type"`
	Text       string          `json:"text,omitempty"`
	ToolName   string          `json:"toolName,omitempty"`
	ToolCallID string          `json:"toolCallId,omitempty"`
	State      string          `json:"state,omitempty"`
	Title      string          `json:"title,omitempty"`
	Input      json.RawMessage `json:"input,omitempty"`
	Output     json.RawMessage `json:"output,omitempty"`
	ErrorText  string          `json:"errorText,omitempty"`
	Approval   *toolApproval   `json:"approval,omitempty"`
}

type toolApproval struct {
	ID       string `json:"id"`
	Approved *bool  `json:"approved,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// DecodeMessage decodes and validates one DefaultChatTransport request.
func DecodeMessage(r io.Reader) (Message, error) {
	if r == nil {
		return Message{}, fmt.Errorf("%w: decode chat request: nil reader", ErrInvalidMessage)
	}
	decoder := json.NewDecoder(r)
	var request chatRequest
	if err := decoder.Decode(&request); err != nil {
		return Message{}, fmt.Errorf("%w: decode chat request: %v", ErrInvalidMessage, err)
	}
	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			err = errors.New("unexpected trailing JSON")
		}
		return Message{}, fmt.Errorf("%w: decode chat request: %v", ErrInvalidMessage, err)
	}
	interactionResponse, err := decodeA3Request(request.A3)
	if err != nil {
		return Message{}, fmt.Errorf("%w: %v", ErrInvalidMessage, err)
	}
	if err := request.validate(); err != nil {
		return Message{}, fmt.Errorf("%w: %v", ErrInvalidMessage, err)
	}
	message := Message{
		chatID: request.ID, trigger: request.Trigger,
		messageID: request.MessageID, messages: request.Messages,
	}
	message.interactionResponse = interactionResponse
	return message, nil
}

// ChatID returns the caller-supplied chat identifier.
func (m Message) ChatID() string { return m.chatID }

// Trigger returns the transport trigger unchanged. DefaultChatTransport
// currently sends submit-message or regenerate-message.
func (m Message) Trigger() string { return m.trigger }

// ID returns the caller-supplied ID of the message that triggered the request.
// It falls back to the most recent user message ID for custom transports that
// omit the top-level messageId field.
func (m Message) ID() string {
	if m.messageID != "" {
		return m.messageID
	}
	message, ok := m.userMessage()
	if !ok {
		return ""
	}
	return message.ID
}

// UserText returns the text parts from the most recent user message.
func (m Message) UserText() string {
	message, ok := m.userMessage()
	if !ok {
		return ""
	}
	parts := make([]string, 0, len(message.Parts))
	for _, part := range message.Parts {
		if part.Type == "text" && part.Text != "" {
			parts = append(parts, part.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// UserMetadata returns a copy of the most recent user message's metadata.
func (m Message) UserMetadata() json.RawMessage {
	message, ok := m.userMessage()
	if !ok || len(message.Metadata) == 0 {
		return nil
	}
	var out bytes.Buffer
	if err := json.Compact(&out, message.Metadata); err != nil {
		return append(json.RawMessage(nil), message.Metadata...)
	}
	return append(json.RawMessage(nil), out.Bytes()...)
}

func (m Message) userMessage() (uiMessage, bool) {
	for i := len(m.messages) - 1; i >= 0; i-- {
		if m.messages[i].Role == "user" {
			return m.messages[i], true
		}
	}
	return uiMessage{}, false
}

func (r chatRequest) validate() error {
	if r.ID == "" {
		return errors.New("request has no chat id")
	}
	for i, message := range r.Messages {
		if message.ID == "" {
			return fmt.Errorf("message %d: missing id", i)
		}
		switch message.Role {
		case "system", "user", "assistant":
		default:
			return fmt.Errorf("message %d: unsupported role %q", i, message.Role)
		}
		for j, part := range message.Parts {
			if !supportedPart(message.Role, part.Type) {
				return fmt.Errorf("message %d part %d: unsupported %s part %q", i, j, message.Role, part.Type)
			}
			if part.Type == "dynamic-tool" {
				if err := part.validateDynamicTool(); err != nil {
					return fmt.Errorf("message %d part %d: %v", i, j, err)
				}
			}
		}
	}
	message := Message{messages: r.Messages}
	if strings.TrimSpace(message.UserText()) == "" {
		return errors.New("request has no user text")
	}
	return nil
}

func decodeA3Request(data json.RawMessage) (*interactionResponsePayload, error) {
	if len(data) == 0 || bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return nil, nil
	}
	var request a3RequestPayload
	if !decodeStrictJSON(data, &request) {
		return nil, errors.New("A3 request payload is malformed")
	}
	if len(request.InteractionResponse) == 0 {
		return nil, nil
	}
	var response interactionResponsePayload
	if !decodeStrictJSON(request.InteractionResponse, &response) || response.InteractionID == "" {
		return nil, errors.New("A3 interaction response is malformed")
	}
	return &response, nil
}

func supportedPart(role, typ string) bool {
	if typ == "text" {
		return true
	}
	if role != "assistant" {
		return false
	}
	return typ == "step-start" || typ == "dynamic-tool" || strings.HasPrefix(typ, "data-")
}

func (m Message) isInteractionContinuation() bool {
	if m.interactionResponse != nil {
		return true
	}
	last, ok := m.lastMessage()
	if !ok || last.Role != "assistant" {
		return false
	}
	for _, part := range last.Parts {
		if part.Type == "dynamic-tool" {
			return true
		}
	}
	return false
}

func (p messagePart) validateDynamicTool() error {
	if p.ToolName == "" {
		return errors.New("dynamic tool has no tool name")
	}
	if p.ToolCallID == "" {
		return errors.New("dynamic tool has no tool call id")
	}
	if len(p.Input) == 0 {
		return errors.New("dynamic tool has no input")
	}
	switch p.State {
	case "input-streaming", "input-available":
		return nil
	case "approval-requested":
		if p.Approval == nil || p.Approval.ID == "" || p.Approval.Approved != nil {
			return errors.New("dynamic tool has invalid pending approval")
		}
		return nil
	case "approval-responded":
		if p.Approval == nil || p.Approval.ID == "" || p.Approval.Approved == nil {
			return errors.New("dynamic tool has invalid approval response")
		}
		return nil
	case "output-available":
		if len(p.Output) == 0 {
			return errors.New("dynamic tool has no output")
		}
		return nil
	case "output-error":
		if p.ErrorText == "" {
			return errors.New("dynamic tool has no error text")
		}
		return nil
	case "output-denied":
		if p.Approval == nil || p.Approval.ID == "" || p.Approval.Approved == nil || *p.Approval.Approved {
			return errors.New("dynamic tool has invalid denied approval")
		}
		return nil
	default:
		return fmt.Errorf("dynamic tool has unsupported state %q", p.State)
	}
}
