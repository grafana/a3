package gemini

import "github.com/grafana/a3/pkg/a3/internal/providers"

// Build returns the Gemini CLI command for req.
func Build(req providers.Request) (providers.CommandSpec, error) {
	args := []string{}
	if req.Prompt != "" {
		args = append(args, "--prompt", req.Prompt)
	}
	args = append(args, req.ExtraArgs...)
	return providers.CommandSpec{
		Path:    providers.CommandPath(req, "A3_GEMINI_BIN", "gemini"),
		Args:    args,
		Env:     req.Env,
		Workdir: req.Workdir,
	}, nil
}
