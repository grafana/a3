package providers

import "errors"

// ErrSessionBusy reports that another client holds the write lock on the
// session the provider tried to resume, so the turn did not start.
var ErrSessionBusy = errors.New("session is already open in another client")
