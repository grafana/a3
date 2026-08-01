package a3

import (
	"crypto/rand"
	"encoding/hex"
	"strconv"
	"time"
)

const (
	runIDPrefix          = "a3-job-"
	poolJobIDPrefix      = "a3-pool-"
	piRPCRequestIDPrefix = "a3-rpc-"
)

func newRunID() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return runIDPrefix + time.Now().UTC().Format("20060102T150405.000000000")
	}
	return runIDPrefix + time.Now().UTC().Format("20060102T150405") + "-" + hex.EncodeToString(b[:])
}

func newPoolJobID(n int64) string {
	return poolJobIDPrefix + strconv.FormatInt(n, 10)
}

func newPiRPCRequestID(n uint64) string {
	return piRPCRequestIDPrefix + strconv.FormatUint(n, 10)
}
