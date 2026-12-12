package a3

import (
	"encoding/json"
	"testing"
)

func TestSessionTreeIsTypedAndReplayed(t *testing.T) {
	c := &Conversation{streamNotify: make(chan struct{})}
	c.appendSessionTree(json.RawMessage(`{"leafId":"u1","entries":[{"id":"u1","parentId":"m0","type":"message","message":{"role":"user","content":[{"type":"text","text":"hello"}]}}]}`))
	c.closeStream()
	n := 0
	for e := range c.Stream(t.Context()) {
		tree, ok := e.(SessionTreeEvent)
		if !ok || tree.LeafID != "u1" || len(tree.Entries) != 1 || tree.Entries[0].Text != "hello" || tree.Entries[0].ParentID != "m0" {
			t.Fatalf("tree = %+v", e)
		}
		n++
	}
	if n != 1 {
		t.Fatalf("got %d trees, want 1", n)
	}
}
