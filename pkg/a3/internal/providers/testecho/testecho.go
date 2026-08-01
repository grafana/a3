package testecho

import "github.com/grafana/a3/pkg/a3/internal/providers"

// Build returns the deterministic testecho command for req.
func Build(req providers.Request) (providers.CommandSpec, error) {
	mode := req.TestEchoMode
	if mode == "" {
		mode = "echo"
	}
	args := []string{mode}
	args = append(args, req.ExtraArgs...)
	return providers.CommandSpec{
		Path:    providers.CommandPath(req, "A3_TESTECHO_BIN", "a3-testecho"),
		Args:    args,
		Env:     req.Env,
		Workdir: req.Workdir,
	}, nil
}
