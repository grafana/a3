package main

import (
	"io"

	"github.com/grafana/a3/pkg/a3"
)

// streamRenderer converts provider stdout events into a compact, human-readable
// conversation view. It understands Claude's stream-json output; lines it does
// not recognize as JSON are passed through unchanged so plain-text providers
// keep working.
type streamRenderer struct {
	w   io.Writer
	raw bool
}

func newStreamRenderer(w io.Writer, raw bool) *streamRenderer {
	return &streamRenderer{w: w, raw: raw}
}

// Prompt emits the initial user prompt as the first "> " line.
func (r *streamRenderer) Prompt(prompt string) {}

// Line renders a single provider stdout event.
func (r *streamRenderer) Line(ev a3.Event) {}

// Close flushes any buffered state.
func (r *streamRenderer) Close() error { return nil }
