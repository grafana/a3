// Package testecho implements a3's deterministic local test provider.
package testecho

import (
	"encoding/json"
	"os"

	"github.com/grafana/a3/internal/providers"
)

// Build returns the deterministic testecho command for req.
func Build(req providers.Request) (providers.CommandSpec, error) {
	args := append([]string(nil), req.ExtraArgs...)
	if len(args) == 0 {
		args = []string{"echo"}
	}
	return providers.CommandSpec{
		Path:    commandPath(req, "A3_TESTECHO_BIN", "a3-testecho"),
		Args:    args,
		Env:     req.Env,
		Workdir: req.Workdir,
	}, nil
}

// Parse recognizes deterministic interaction control records emitted by the
// test provider. They are consumed by Runtime and are not assistant text.
func Parse(data string) providers.StreamEvent {
	var envelope struct {
		Type string `json:"type"`
	}
	if json.Unmarshal([]byte(data), &envelope) != nil || envelope.Type != "a3_interaction" {
		return providers.StreamEvent{}
	}
	return providers.StreamEvent{Recognized: true}
}

func commandPath(req providers.Request, envKey, fallback string) string {
	if req.CommandPath != "" {
		return req.CommandPath
	}
	if value := os.Getenv(envKey); value != "" {
		return value
	}
	return fallback
}
