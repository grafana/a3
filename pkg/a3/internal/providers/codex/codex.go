package codex

import "github.com/grafana/a3/pkg/a3/internal/providers"

// Build returns the Codex CLI command for req.
func Build(req providers.Request) (providers.CommandSpec, error) {
	if _, err := providers.LookupConversation(req, "codex"); err != nil {
		return providers.CommandSpec{}, err
	}
	if err := providers.RejectManagedArgs(req.ExtraArgs,
		"--stdio", "--listen", "--ws-auth", "--ws-token-file", "--ws-token-sha256", "--ws-shared-secret-file", "--ws-issuer", "--ws-audience", "--ws-max-clock-skew-seconds",
	); err != nil {
		return providers.CommandSpec{}, err
	}
	args := []string{"app-server", "--stdio"}
	args = append(args, req.ExtraArgs...)
	return providers.CommandSpec{
		Path:    providers.CommandPath(req, "A3_CODEX_BIN", "codex"),
		Args:    args,
		Env:     req.Env,
		Workdir: req.Workdir,
	}, nil
}
