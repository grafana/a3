package pi

import (
	"path/filepath"
	"strings"
)

const (
	maxExtensionKeyBytes    = 256
	maxExtensionStatusBytes = 4096
	maxExtensionWidgetLines = 32
	maxExtensionWidgetLineB = 1024
	maxExtensionNoticeBytes = 4096
	maxCompactionSummaryB   = 8192
	maxExtensionErrorBytes  = 2000
	maxClearedQueueNoticeB  = 2000
)

// CompactionEvent reports Pi's compaction lifecycle (manual, threshold, or
// overflow auto-compaction).
type CompactionEvent struct {
	ID           string
	Status       string // "running", "completed", "failed", "cancelled"
	Reason       string // "manual", "threshold", "overflow"
	Summary      string
	Error        string
	TokensBefore int
	TokensAfter  int
}

// SystemNoticeEvent reports an extension notification, error, custom message,
// retry status, or cleared-queue receipt.
type SystemNoticeEvent struct {
	ID         string
	Level      string // "info", "warning", "error"
	Title      string
	Message    string
	Source     string // "notify", "extension_error", "custom_message", "queue_cleared", "auto_retry", "branch_summary"
	CustomType string
}

// ExtensionStatusEvent updates or clears one Pi extension status slot.
// Empty Text clears the status for Key.
type ExtensionStatusEvent struct {
	Key  string
	Text string
}

// ExtensionWidgetEvent updates or clears one Pi extension widget slot.
// Empty Lines clears the widget for Key.
type ExtensionWidgetEvent struct {
	Key       string
	Lines     []string
	Placement string // "aboveEditor" or "belowEditor"
}

func extensionDisplayName(extensionPath string) string {
	cleaned := strings.TrimSpace(extensionPath)
	if cleaned == "" {
		return "Pi extension"
	}
	base := filepath.Base(cleaned)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	if strings.EqualFold(stem, "index") {
		parent := filepath.Base(filepath.Dir(cleaned))
		if parent != "" && parent != "." && parent != string(filepath.Separator) {
			return parent
		}
	}
	if stem != "" {
		return stem
	}
	return base
}
