package providers

import "errors"

// ErrThreadNotRunning reports a request to stop a child thread that the
// runtime does not know as running, such as one that already ended.
var ErrThreadNotRunning = errors.New("the subagent is not running")
