package a3

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strconv"
	"time"
)

const (
	chatIDPrefix         = "a3-chat-"
	poolChatIDPrefix     = "a3-pool-"
	piRPCRequestIDPrefix = "a3-rpc-"
)

func newChatID() string {
	now := time.Now().UTC()
	var b [6]byte
	if _, err := rand.Read(b[:]); err == nil {
		return chatIDPrefix + now.Format("20060102T150405") + "-" + hex.EncodeToString(b[:])
	}
	return chatIDPrefix + now.Format("20060102T150405") + "-" + fmt.Sprintf("%012x", uint64(now.UnixNano())&0xffffffffffff)
}

func newPoolChatID(n int64) string {
	return poolChatIDPrefix + strconv.FormatInt(n, 10)
}

func newPiRPCRequestID(n uint64) string {
	return piRPCRequestIDPrefix + strconv.FormatUint(n, 10)
}
