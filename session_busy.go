package a3

import "github.com/grafana/a3/internal/providers"

// ErrSessionBusy reports that another client holds the write lock on the
// session the provider tried to resume, so the turn did not start.
var ErrSessionBusy = providers.ErrSessionBusy

// SessionBusyEvent reports that the requested session is held by another writer.
// The turn finishes with ErrSessionBusy so callers can choose when to retry or fork.
type SessionBusyEvent struct {
	Continuation Continuation `json:"continuation"`
}

func (SessionBusyEvent) streamEvent() {}
