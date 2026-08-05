package a3

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strconv"
	"time"
)

const (
	conversationIDPrefix = "a3-conversation-"
	piRPCRequestIDPrefix = "a3-rpc-"
)

func newConversationID() string {
	now := time.Now().UTC()
	var b [6]byte
	if _, err := rand.Read(b[:]); err == nil {
		return conversationIDPrefix + now.Format("20060102T150405") + "-" + hex.EncodeToString(b[:])
	}
	return conversationIDPrefix + now.Format("20060102T150405") + "-" + fmt.Sprintf("%012x", uint64(now.UnixNano())&0xffffffffffff)
}

func newPiRPCRequestID(n uint64) string {
	return piRPCRequestIDPrefix + strconv.FormatUint(n, 10)
}
