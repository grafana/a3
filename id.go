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
