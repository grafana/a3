package aiui

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
)

type chunkType string

const (
	chunkStart      chunkType = "start"
	chunkStartStep  chunkType = "start-step"
	chunkTextStart  chunkType = "text-start"
	chunkTextDelta  chunkType = "text-delta"
	chunkTextEnd    chunkType = "text-end"
	chunkFinishStep chunkType = "finish-step"
	chunkFinish     chunkType = "finish"
	chunkAbort      chunkType = "abort"
	chunkError      chunkType = "error"
)

var (
	errStreamingUnsupported = errors.New("ai-ui: HTTP streaming unsupported")
	errStreamClosed         = errors.New("ai-ui: stream closed")
	dataNamePattern         = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
)

type chunk struct {
	Type            chunkType
	MessageID       string
	ID              string
	Delta           string
	ErrorText       string
	Reason          string
	FinishReason    string
	MessageMetadata any
	data            any
	dataSet         bool
	Transient       bool
}

// Data describes an application data update for ChatOptions.InitialData or
// NamedData.
type Data struct {
	// Name becomes the chunk type data-{name}. "activity", "continuation",
	// "conversation", and "interaction" are reserved for provider-neutral a3
	// stream events, along with the concrete a3.<name> library event names
	// listed in the package README. Other a3.* names remain application-owned.
	Name string
	// ID optionally identifies stateful data that later chunks can reconcile.
	ID string
	// Value must be JSON encodable.
	Value any
	// Transient prevents the AI SDK client from adding this data to the message.
	Transient bool
}

func startChunk(messageID string, metadata any) chunk {
	return chunk{Type: chunkStart, MessageID: messageID, MessageMetadata: metadata}
}

func finishChunk(reason string, metadata any) chunk {
	return chunk{Type: chunkFinish, FinishReason: reason, MessageMetadata: metadata}
}

func newDataChunk(data Data) (chunk, error) {
	if !dataNamePattern.MatchString(data.Name) || strings.HasPrefix(data.Name, "data-") {
		return chunk{}, fmt.Errorf("invalid data chunk name %q", data.Name)
	}
	return chunk{
		Type:      chunkType("data-" + data.Name),
		ID:        data.ID,
		data:      data.Value,
		dataSet:   true,
		Transient: data.Transient,
	}, nil
}

func (c chunk) MarshalJSON() ([]byte, error) {
	typeChunk := struct {
		Type chunkType `json:"type"`
	}{Type: c.Type}
	switch c.Type {
	case chunkStart:
		return json.Marshal(struct {
			Type            chunkType `json:"type"`
			MessageID       string    `json:"messageId,omitempty"`
			MessageMetadata any       `json:"messageMetadata,omitempty"`
		}{c.Type, c.MessageID, c.MessageMetadata})
	case chunkTextStart, chunkTextEnd:
		return json.Marshal(struct {
			Type chunkType `json:"type"`
			ID   string    `json:"id"`
		}{c.Type, c.ID})
	case chunkTextDelta:
		return json.Marshal(struct {
			Type  chunkType `json:"type"`
			ID    string    `json:"id"`
			Delta string    `json:"delta"`
		}{c.Type, c.ID, c.Delta})
	case chunkFinish:
		return json.Marshal(struct {
			Type            chunkType `json:"type"`
			FinishReason    string    `json:"finishReason,omitempty"`
			MessageMetadata any       `json:"messageMetadata,omitempty"`
		}{c.Type, c.FinishReason, c.MessageMetadata})
	case chunkAbort:
		return json.Marshal(struct {
			Type   chunkType `json:"type"`
			Reason string    `json:"reason,omitempty"`
		}{c.Type, c.Reason})
	case chunkError:
		return json.Marshal(struct {
			Type      chunkType `json:"type"`
			ErrorText string    `json:"errorText"`
		}{c.Type, c.ErrorText})
	case chunkStartStep, chunkFinishStep:
		return json.Marshal(typeChunk)
	default:
		if !strings.HasPrefix(string(c.Type), "data-") || !c.dataSet {
			return nil, fmt.Errorf("unsupported UIMessage chunk type %q", c.Type)
		}
		return json.Marshal(struct {
			Type      chunkType `json:"type"`
			ID        string    `json:"id,omitempty"`
			Data      any       `json:"data"`
			Transient bool      `json:"transient,omitempty"`
		}{c.Type, c.ID, c.data, c.Transient})
	}
}

type chunkWriter interface {
	writeChunk(chunk) error
	close() error
}

type sseWriter struct {
	w       http.ResponseWriter
	flusher http.Flusher
	mu      sync.Mutex
	closed  bool
}

func newSSEWriter(w http.ResponseWriter) (*sseWriter, error) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return nil, errStreamingUnsupported
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("x-vercel-ai-ui-message-stream", "v1")
	return &sseWriter{w: w, flusher: flusher}, nil
}

func (w *sseWriter) writeChunk(chunk chunk) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return errStreamClosed
	}
	data, err := json.Marshal(chunk)
	if err != nil {
		return fmt.Errorf("encode UIMessage chunk: %w", err)
	}
	if _, err := fmt.Fprintf(w.w, "data: %s\n\n", data); err != nil {
		return fmt.Errorf("write UIMessage chunk: %w", err)
	}
	w.flusher.Flush()
	return nil
}

func (w *sseWriter) close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	if _, err := fmt.Fprint(w.w, "data: [DONE]\n\n"); err != nil {
		return fmt.Errorf("write UIMessage terminator: %w", err)
	}
	w.flusher.Flush()
	w.closed = true
	return nil
}
