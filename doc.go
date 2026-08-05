// Package a3 runs CLI coding agents behind one provider-neutral Go API.
//
// Create a [Client] with [New], describe work with a [Request], and use
// [Client.Ask] for a settled response or [Client.Enqueue] for ordered process,
// text, and activity events.
package a3
