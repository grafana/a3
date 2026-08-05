// Package testecho implements A3's deterministic local test provider.
package testecho

import (
	"github.com/grafana/a3/providers"
	"github.com/grafana/a3/providers/internal/providerutil"
)

// Build returns the deterministic testecho command for req.
func Build(req providers.Request) (providers.CommandSpec, error) {
	args := append([]string(nil), req.ExtraArgs...)
	if len(args) == 0 {
		args = []string{"echo"}
	}
	return providers.CommandSpec{
		Path:    providerutil.CommandPath(req, "A3_TESTECHO_BIN", "a3-testecho"),
		Args:    args,
		Env:     req.Env,
		Workdir: req.Workdir,
	}, nil
}
