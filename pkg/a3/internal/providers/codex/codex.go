package codex

import "github.com/grafana/a3/pkg/a3/internal/providers"

// Build returns the Codex CLI command for req.
func Build(req providers.Request) (providers.CommandSpec, error) {
	args := []string{"exec"}
	conv, err := providers.LookupConversation(req, "codex")
	if err != nil {
		return providers.CommandSpec{}, err
	}
	if conv != "" {
		args = append(args, "resume", conv)
	}
	args = append(args, req.ExtraArgs...)
	if req.Prompt != "" {
		args = append(args, req.Prompt)
	}
	return providers.CommandSpec{
		Path:    providers.CommandPath(req, "A3_CODEX_BIN", "codex"),
		Args:    args,
		Env:     req.Env,
		Workdir: req.Workdir,
	}, nil
}
