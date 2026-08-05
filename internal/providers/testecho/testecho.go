// Package testecho implements a3's deterministic local test provider.
package testecho

import (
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

func commandPath(req providers.Request, envKey, fallback string) string {
	if req.CommandPath != "" {
		return req.CommandPath
	}
	if value := os.Getenv(envKey); value != "" {
		return value
	}
	return fallback
}
