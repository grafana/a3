package a3

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"time"
)

const conversationIDPrefix = "a3-conversation-"

func newConversationID() string {
	now := time.Now().UTC()
	var b [6]byte
	if _, err := rand.Read(b[:]); err == nil {
		return conversationIDPrefix + now.Format("20060102T150405") + "-" + hex.EncodeToString(b[:])
	}
	return conversationIDPrefix + now.Format("20060102T150405") + "-" + fmt.Sprintf("%012x", uint64(now.UnixNano())&0xffffffffffff)
}

// newProcessOwner returns a client's proc.OwnerEnv value.
func newProcessOwner() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("a3-client-%x", time.Now().UnixNano())
	}
	return "a3-client-" + hex.EncodeToString(b[:])
}
