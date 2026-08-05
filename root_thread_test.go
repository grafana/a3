package a3

import "testing"

func TestConversationIsRootThread(t *testing.T) {
	t.Parallel()

	conversation := &Conversation{}
	if !conversation.IsRootThread("") {
		t.Fatal("empty thread ID should identify the root thread")
	}
	if conversation.IsRootThread("child") {
		t.Fatal("non-empty thread ID should identify a child thread")
	}
}
