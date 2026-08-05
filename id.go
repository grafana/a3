package a3

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"time"
)

const conversationIDPrefix = "a3-conversation-"

const (
	interactionIDPrefix     = "a3-interaction-"
	interactionPartIDPrefix = "a3-choice-"
)

func newConversationID() string {
	now := time.Now().UTC()
	var b [6]byte
	if _, err := rand.Read(b[:]); err == nil {
		return conversationIDPrefix + now.Format("20060102T150405") + "-" + hex.EncodeToString(b[:])
	}
	return conversationIDPrefix + now.Format("20060102T150405") + "-" + fmt.Sprintf("%012x", uint64(now.UnixNano())&0xffffffffffff)
}

func newInteractionID() string {
	return newRandomID(interactionIDPrefix)
}

func newInteractionPartID() string {
	return newRandomID(interactionPartIDPrefix)
}

func newRandomID(prefix string) string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err == nil {
		return prefix + hex.EncodeToString(b[:])
	}
	return prefix + fmt.Sprintf("%024x", uint64(time.Now().UnixNano()))
}
