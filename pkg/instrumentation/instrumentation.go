// Package instrumentation defines the process-launch extension point used by
// A3 and observability-specific implementations.
package instrumentation

import (
	"context"

	"github.com/grafana/a3/pkg/proc"
)

// Instrumenter prepares a command immediately before A3 launches it.
//
// Implementations may wrap the executable or add process environment. They do
// not receive A3 lifecycle events; callers use the separate process stream and
// lifecycle hook APIs for those.
//
// Instrument may be called concurrently and should treat command as a value.
type Instrumenter interface {
	Instrument(context.Context, proc.Command) (proc.Command, error)
}
