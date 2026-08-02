package claude

import "github.com/grafana/a3/pkg/a3/internal/providers"

// Build returns the Claude CLI command for req.
func Build(req providers.Request) (providers.CommandSpec, error) {
	if err := providers.RejectManagedArgs(req.ExtraArgs, "--output-format", "--verbose", "--include-partial-messages"); err != nil {
		return providers.CommandSpec{}, err
	}
	args := []string{}
	if req.Prompt != "" {
		args = append(args, "-p", req.Prompt)
	}
	conv, err := providers.LookupConversation(req, "claude")
	if err != nil {
		return providers.CommandSpec{}, err
	}
	if conv != "" {
		args = append(args, "--resume", conv)
	}
	args = append(args, "--output-format", "stream-json", "--verbose", "--include-partial-messages")
	args = append(args, req.ExtraArgs...)
	return providers.CommandSpec{
		Path:    providers.CommandPath(req, "A3_CLAUDE_BIN", "claude"),
		Args:    args,
		Env:     req.Env,
		Workdir: req.Workdir,
	}, nil
}
