package opencode

import "github.com/grafana/a3/pkg/a3/internal/providers"

// Build returns the OpenCode CLI command for req.
func Build(req providers.Request) (providers.CommandSpec, error) {
	if err := providers.RejectManagedArgs(req.ExtraArgs, "--format"); err != nil {
		return providers.CommandSpec{}, err
	}
	args := []string{"run"}
	conv, err := providers.LookupConversation(req, "opencode")
	if err != nil {
		return providers.CommandSpec{}, err
	}
	if conv != "" {
		args = append(args, "--session", conv)
	}
	args = append(args, "--format", "json")
	args = append(args, req.ExtraArgs...)
	if req.Prompt != "" {
		args = append(args, "--", req.Prompt)
	}
	return providers.CommandSpec{
		Path:    providers.CommandPath(req, "A3_OPENCODE_BIN", "opencode"),
		Args:    args,
		Env:     req.Env,
		Workdir: req.Workdir,
	}, nil
}
