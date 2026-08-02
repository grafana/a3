// Package aiui connects A3 processes to the Vercel AI SDK UIMessage protocol.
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
// every upstream UIMessage field as part of A3's compatibility promise.
type Message struct {
	chatID    string
	trigger   string
	messageID string
	messages  []uiMessage
}

type chatRequest struct {
	ID        string      `json:"id"`
	Messages  []uiMessage `json:"messages"`
	Trigger   string      `json:"trigger,omitempty"`
	MessageID string      `json:"messageId,omitempty"`
}

type uiMessage struct {
	ID       string          `json:"id"`
	Role     string          `json:"role"`
	Metadata json.RawMessage `json:"metadata,omitempty"`
	Parts    []messagePart   `json:"parts"`
}

type messagePart struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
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
	if err := request.validate(); err != nil {
		return Message{}, fmt.Errorf("%w: %v", ErrInvalidMessage, err)
	}
	return Message{
		chatID:    request.ID,
		trigger:   request.Trigger,
		messageID: request.MessageID,
		messages:  request.Messages,
	}, nil
}

// ChatID returns the caller-supplied chat identifier.
func (m Message) ChatID() string { return m.chatID }

// Trigger returns submit-message or regenerate-message when supplied by the
// transport.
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
			if supportedPart(message.Role, part.Type) {
				continue
			}
			return fmt.Errorf("message %d part %d: unsupported %s part %q", i, j, message.Role, part.Type)
		}
	}
	if strings.TrimSpace((Message{messages: r.Messages}).UserText()) == "" {
		return errors.New("request has no user text")
	}
	return nil
}

func supportedPart(role, typ string) bool {
	if typ == "text" {
		return true
	}
	if role != "assistant" {
		return false
	}
	return typ == "step-start" || strings.HasPrefix(typ, "data-")
}
