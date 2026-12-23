package a3

import (
	"slices"

	providerpi "github.com/grafana/a3/internal/providers/pi"
)

// CompactionEvent reports live compaction progress and completion from a
// provider such as Pi (both manual /compact and auto-compaction).
type CompactionEvent struct {
	ID           string `json:"id"`
	Status       Status `json:"status"`
	Reason       string `json:"reason"`
	Summary      string `json:"summary"`
	Error        string `json:"error"`
	TokensBefore int    `json:"tokensBefore"`
	TokensAfter  int    `json:"tokensAfter"`
}

func (CompactionEvent) streamEvent() {}

// NoticeEvent reports a provider or extension notice, error, custom message,
// retry status, or cleared-queue receipt.
type NoticeEvent struct {
	ID         string `json:"id"`
	Level      string `json:"level"` // "info", "warning", "error"
	Title      string `json:"title"`
	Message    string `json:"message"`
	Source     string `json:"source"` // "notify", "extension_error", "custom_message", "queue_cleared", "auto_retry", "branch_summary"
	CustomType string `json:"customType"`
}

func (NoticeEvent) streamEvent() {}

// ExtensionStatusEvent updates or clears one provider extension status slot.
// Empty Text clears Key.
type ExtensionStatusEvent struct {
	Key  string `json:"key"`
	Text string `json:"text"`
}

func (ExtensionStatusEvent) streamEvent() {}

// ExtensionWidgetEvent updates or clears one provider extension widget slot.
// Empty Lines clears Key.
type ExtensionWidgetEvent struct {
	Key       string   `json:"key"`
	Lines     []string `json:"lines"`
	Placement string   `json:"placement"` // "aboveEditor" or "belowEditor"
}

func (ExtensionWidgetEvent) streamEvent() {}

// EditorTextEvent carries composer text suggested by an extension (Pi's
// set_editor_text UI request).
type EditorTextEvent struct {
	Text string `json:"text"`
}

func (EditorTextEvent) streamEvent() {}

func (r *Conversation) appendPiCompaction(ev providerpi.CompactionEvent) {
	status := StatusRunning
	switch ev.Status {
	case "completed":
		status = StatusCompleted
	case "failed":
		status = StatusFailed
	case "cancelled":
		status = StatusStopped
	}
	r.appendSimpleStreamEvent(CompactionEvent{
		ID:           ev.ID,
		Status:       status,
		Reason:       ev.Reason,
		Summary:      ev.Summary,
		Error:        ev.Error,
		TokensBefore: ev.TokensBefore,
		TokensAfter:  ev.TokensAfter,
	})
}

func (r *Conversation) appendPiNotice(ev providerpi.SystemNoticeEvent) {
	r.appendSimpleStreamEvent(NoticeEvent{
		ID:         ev.ID,
		Level:      ev.Level,
		Title:      ev.Title,
		Message:    ev.Message,
		Source:     ev.Source,
		CustomType: ev.CustomType,
	})
}

func (r *Conversation) appendPiExtensionStatus(ev providerpi.ExtensionStatusEvent) {
	r.appendSimpleStreamEvent(ExtensionStatusEvent{Key: ev.Key, Text: ev.Text})
}

func (r *Conversation) appendPiExtensionWidget(ev providerpi.ExtensionWidgetEvent) {
	r.appendSimpleStreamEvent(ExtensionWidgetEvent{
		Key:       ev.Key,
		Lines:     slices.Clone(ev.Lines),
		Placement: ev.Placement,
	})
}

func (r *Conversation) appendPiEditorText(text string) {
	r.appendSimpleStreamEvent(EditorTextEvent{Text: text})
}

func (r *Conversation) appendSimpleStreamEvent(event StreamEvent) {
	r.deliverStreamOperation(func() string {
		r.streamMu.Lock()
		defer r.streamMu.Unlock()
		r.appendStreamLocked(event)
		return ""
	})
}
