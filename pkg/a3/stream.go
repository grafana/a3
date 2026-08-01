package a3

import (
	"context"
	"encoding/json"
	"strings"
)

const defaultStreamID = "agent"

type streamFragment struct {
	id       string
	delta    string
	text     string
	complete bool
}

// Stream returns provider-neutral assistant text events for the process.
//
// The stream replays events that happened before the caller subscribed, emits
// new events until the process finishes, and then closes. Canceling ctx stops this
// subscriber only; it does not stop the process.
func (r *Process) Stream(ctx context.Context) <-chan StreamEvent {
	if ctx == nil {
		ctx = context.Background()
	}
	out := make(chan StreamEvent)
	go func() {
		defer close(out)
		next := 0
		for {
			r.streamMu.Lock()
			for next < len(r.streamEvents) {
				event := r.streamEvents[next]
				next++
				r.streamMu.Unlock()
				select {
				case out <- event:
				case <-ctx.Done():
					return
				}
				r.streamMu.Lock()
			}
			if r.streamClosed {
				r.streamMu.Unlock()
				return
			}
			notify := r.streamNotify
			r.streamMu.Unlock()

			select {
			case <-notify:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out
}

func (r *Process) appendStreamFromEvent(ev Event) {
	if ev.Type != EventStdout {
		return
	}
	fragments, ok := parseStreamFragments(r.req.Provider, ev.Data)
	if !ok {
		r.appendStreamDelta("stdout", ev.Data+"\n")
		return
	}
	for _, fragment := range fragments {
		id := fragment.id
		if id == "" {
			id = defaultStreamID
		}
		if fragment.complete {
			r.appendStreamText(id, fragment.text)
			continue
		}
		r.appendStreamDelta(id, fragment.delta)
	}
}

func (r *Process) appendStreamDelta(id, delta string) {
	if delta == "" {
		return
	}
	r.streamMu.Lock()
	defer r.streamMu.Unlock()
	r.streamText += delta
	r.appendStreamLocked(StreamEvent{ID: id, Text: r.streamText, Delta: delta})
}

func (r *Process) appendStreamText(id, text string) {
	if text == "" {
		return
	}
	r.streamMu.Lock()
	defer r.streamMu.Unlock()
	if text == r.streamText {
		return
	}
	delta := text
	if strings.HasPrefix(text, r.streamText) {
		delta = strings.TrimPrefix(text, r.streamText)
	}
	if delta == "" {
		return
	}
	r.streamText += delta
	r.appendStreamLocked(StreamEvent{ID: id, Text: r.streamText, Delta: delta})
}

func (r *Process) appendStreamLocked(event StreamEvent) {
	r.streamEvents = append(r.streamEvents, event)
	notify := r.streamNotify
	r.streamNotify = make(chan struct{})
	close(notify)
}

func (r *Process) closeStream() {
	r.streamMu.Lock()
	defer r.streamMu.Unlock()
	if r.streamClosed {
		return
	}
	r.streamClosed = true
	notify := r.streamNotify
	r.streamNotify = make(chan struct{})
	close(notify)
}

func (r *Process) streamMessage() string {
	r.streamMu.Lock()
	defer r.streamMu.Unlock()
	return r.streamText
}

func parseStreamFragments(provider Provider, data string) ([]streamFragment, bool) {
	trimmed := strings.TrimSpace(data)
	if trimmed == "" || trimmed[0] != '{' {
		return nil, false
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &envelope); err != nil {
		return nil, false
	}
	method := jsonString(envelope["method"])
	if method != "" {
		return parseAppServerNotification(method, envelope["params"])
	}
	typ := jsonString(envelope["type"])
	if typ == "" {
		return nil, false
	}

	switch typ {
	case "stream_event":
		return parseClaudeStreamEvent(envelope["event"]), true
	case "assistant":
		if text := assistantMessageText(envelope["message"]); text != "" {
			return []streamFragment{{id: defaultStreamID, text: text, complete: true}}, true
		}
		return nil, true
	case "result":
		if text := jsonString(envelope["result"]); text != "" {
			return []streamFragment{{id: defaultStreamID, text: text, complete: true}}, true
		}
		return nil, true
	case "message":
		return parseMessageEvent(envelope), true
	case "text":
		return parseTextEvent(envelope), true
	case "message_update":
		return parsePiMessageUpdate(envelope), true
	case "message_end":
		if text := assistantMessageText(envelope["message"]); text != "" {
			return []streamFragment{{id: defaultStreamID, text: text, complete: true}}, true
		}
		return nil, true
	default:
		_ = provider
		return nil, true
	}
}

func parseAppServerNotification(method string, params json.RawMessage) ([]streamFragment, bool) {
	switch method {
	case "item/agentMessage/delta":
		var value struct {
			ItemID string `json:"itemId"`
			Delta  string `json:"delta"`
		}
		if err := json.Unmarshal(params, &value); err != nil || value.Delta == "" {
			return nil, true
		}
		return []streamFragment{{id: value.ItemID, delta: value.Delta}}, true
	case "item/completed":
		var value struct {
			Item struct {
				ID      string          `json:"id"`
				Type    string          `json:"type"`
				Message json.RawMessage `json:"message"`
				Content json.RawMessage `json:"content"`
				Text    string          `json:"text"`
			} `json:"item"`
		}
		if err := json.Unmarshal(params, &value); err != nil || value.Item.Type != "agentMessage" {
			return nil, true
		}
		text := value.Item.Text
		if text == "" {
			text = assistantMessageText(value.Item.Message)
		}
		if text == "" {
			text = contentText(value.Item.Content)
		}
		if text == "" {
			return nil, true
		}
		return []streamFragment{{id: value.Item.ID, text: text, complete: true}}, true
	default:
		return nil, true
	}
}

func parseClaudeStreamEvent(raw json.RawMessage) []streamFragment {
	var value struct {
		Type  string `json:"type"`
		Delta struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"delta"`
	}
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil
	}
	if value.Type != "content_block_delta" || value.Delta.Type != "text_delta" || value.Delta.Text == "" {
		return nil
	}
	return []streamFragment{{id: defaultStreamID, delta: value.Delta.Text}}
}

func parseMessageEvent(envelope map[string]json.RawMessage) []streamFragment {
	var value struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
		Delta   bool            `json:"delta"`
	}
	if err := json.Unmarshal(mustMarshal(envelope), &value); err != nil {
		return nil
	}
	if value.Role != "assistant" {
		return nil
	}
	text := contentText(value.Content)
	if text == "" {
		return nil
	}
	if value.Delta {
		return []streamFragment{{id: defaultStreamID, delta: text}}
	}
	return []streamFragment{{id: defaultStreamID, text: text, complete: true}}
}

func parseTextEvent(envelope map[string]json.RawMessage) []streamFragment {
	var value struct {
		Text string `json:"text"`
		Part struct {
			Text string `json:"text"`
		} `json:"part"`
	}
	if err := json.Unmarshal(mustMarshal(envelope), &value); err != nil {
		return nil
	}
	text := value.Text
	if text == "" {
		text = value.Part.Text
	}
	if text == "" {
		return nil
	}
	return []streamFragment{{id: defaultStreamID, delta: text}}
}

func parsePiMessageUpdate(envelope map[string]json.RawMessage) []streamFragment {
	raw := envelope["assistantMessageEvent"]
	if len(raw) == 0 {
		raw = envelope["message"]
	}
	var value struct {
		Type  string `json:"type"`
		Text  string `json:"text"`
		Delta string `json:"delta"`
	}
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil
	}
	text := value.Text
	if text == "" {
		text = value.Delta
	}
	if text == "" || (value.Type != "text_delta" && value.Type != "text_start") {
		return nil
	}
	return []streamFragment{{id: defaultStreamID, delta: text}}
}

func assistantMessageText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var value struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(raw, &value); err != nil {
		return ""
	}
	if value.Role != "" && value.Role != "assistant" {
		return ""
	}
	return contentText(value.Content)
}

func contentText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return ""
	}
	var b strings.Builder
	for _, block := range blocks {
		if block.Type == "" || block.Type == "text" {
			b.WriteString(block.Text)
		}
	}
	return b.String()
}

func jsonString(raw json.RawMessage) string {
	var s string
	_ = json.Unmarshal(raw, &s)
	return s
}

func mustMarshal(value any) []byte {
	data, _ := json.Marshal(value)
	return data
}
