// Package grafana instruments A3 process launches with Grafana Agent
// Observability's agento11y launcher.
package grafana

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/grafana/a3/pkg/instrumentation"
	"github.com/grafana/a3/pkg/proc"
)

var (
	// ErrUnsupportedAgent reports an agent the agento11y launcher cannot wrap.
	ErrUnsupportedAgent = errors.New("Grafana Agent Observability cannot instrument agent")
	// ErrInvalidTag reports a tag that is not a key=value pair with a
	// non-empty key.
	ErrInvalidTag = errors.New("invalid Grafana Agent Observability tag")
)

// Config configures Grafana Agent Observability instrumentation.
type Config struct {
	// Agent is the agento11y agent name. A3 providers use claude, codex,
	// opencode, or pi.
	Agent string
	// Launcher overrides the agento11y executable. Empty uses A3_O11Y_BIN when
	// set and otherwise resolves agento11y from PATH.
	Launcher string
	// Tags are key=value labels attached to the captured process.
	Tags []string
}

// Instrumenter wraps process commands with the agento11y launcher.
type Instrumenter struct {
	agent    string
	launcher string
	tags     []string
}

// New returns Grafana Agent Observability instrumentation for config.
//
// Configuration is copied. Agent and tag validation happens when A3 prepares
// the process command, so startup reports configuration failures consistently
// with other instrumentation failures.
func New(config Config) *Instrumenter {
	launcher := config.Launcher
	if launcher == "" {
		launcher = os.Getenv("A3_O11Y_BIN")
	}
	if launcher == "" {
		launcher = "agento11y"
	}
	return &Instrumenter{
		agent:    config.Agent,
		launcher: launcher,
		tags:     append([]string(nil), config.Tags...),
	}
}

// Instrument wraps command with agento11y while preserving the underlying
// arguments, environment, and working directory.
func (i *Instrumenter) Instrument(_ context.Context, command proc.Command) (proc.Command, error) {
	if !supportedAgent(i.agent) {
		return proc.Command{}, fmt.Errorf("%w: %s", ErrUnsupportedAgent, i.agent)
	}

	args := []string{i.agent}
	for _, tag := range i.tags {
		if !validTag(tag) {
			return proc.Command{}, fmt.Errorf("%w: %q (want key=value)", ErrInvalidTag, tag)
		}
		args = append(args, "--tag", tag)
	}
	args = append(args, "--")
	args = append(args, command.Args...)
	return proc.Command{
		Path:    i.launcher,
		Args:    args,
		Env:     command.Env,
		Workdir: command.Workdir,
	}, nil
}

func supportedAgent(agent string) bool {
	switch agent {
	case "claude", "codex", "opencode", "pi":
		return true
	default:
		return false
	}
}

func validTag(tag string) bool {
	key, _, ok := strings.Cut(tag, "=")
	return ok && strings.TrimSpace(key) != ""
}

var _ instrumentation.Instrumenter = (*Instrumenter)(nil)
