// Test overview:
//
// System under test: generated conversation IDs.
// These tests exercise the documented public ID format and stable prefix.
// The suite protects external callers from accidental ID shape changes.

package a3

import (
	"regexp"
	"testing"
)

func TestIDFormats(t *testing.T) {
	t.Parallel()

	conversationIDPattern := regexp.MustCompile(`^a3-conversation-\d{8}T\d{6}-[0-9a-f]{12}$`)
	if id := newConversationID(); !conversationIDPattern.MatchString(id) {
		t.Fatalf("conversation ID = %q, want a3-conversation-YYYYMMDDTHHMMSS-xxxxxxxxxxxx", id)
	}
}
