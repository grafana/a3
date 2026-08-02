package qwen

import "github.com/grafana/a3/pkg/a3/internal/providers"

// Build returns the Qwen CLI command for req.
func Build(req providers.Request) (providers.CommandSpec, error) {
	if err := providers.RejectManagedArgs(req.ExtraArgs, "--output-format", "-o", "--include-partial-messages"); err != nil {
		return providers.CommandSpec{}, err
	}
	args := []string{}
	conv, err := providers.LookupConversation(req, "qwen")
	if err != nil {
		return providers.CommandSpec{}, err
	}
	if conv != "" {
		args = append(args, "--resume", conv)
	}
	if req.Prompt != "" {
		args = append(args, "--prompt", req.Prompt)
	}
	args = append(args, "--output-format", "stream-json", "--include-partial-messages")
	args = append(args, req.ExtraArgs...)
	return providers.CommandSpec{
		Path:    providers.CommandPath(req, "A3_QWEN_BIN", "qwen"),
		Args:    args,
		Env:     req.Env,
		Workdir: req.Workdir,
	}, nil
}
