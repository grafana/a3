package testecho

import "github.com/grafana/a3/pkg/a3/internal/providers"

// Build returns the deterministic testecho command for req.
func Build(req providers.Request) (providers.CommandSpec, error) {
	args := append([]string(nil), req.ExtraArgs...)
	if len(args) == 0 {
		args = []string{"echo"}
	}
	return providers.CommandSpec{
		Path:    providers.CommandPath(req, "A3_TESTECHO_BIN", "a3-testecho"),
		Args:    args,
		Env:     req.Env,
		Workdir: req.Workdir,
	}, nil
}
