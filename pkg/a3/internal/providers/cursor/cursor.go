package cursor

import "github.com/grafana/a3/pkg/a3/internal/providers"

// Build returns the Cursor Agent CLI command for req.
func Build(req providers.Request) (providers.CommandSpec, error) {
	if err := providers.RejectManagedArgs(req.ExtraArgs, "-p", "--print", "-f", "--force", "--output-format", "--stream-partial-output", "--resume"); err != nil {
		return providers.CommandSpec{}, err
	}
	args := []string{"-p", "--force", "--output-format", "stream-json", "--stream-partial-output"}
	conv, err := providers.LookupConversation(req, "cursor")
	if err != nil {
		return providers.CommandSpec{}, err
	}
	if conv != "" {
		args = append(args, "--resume", conv)
	}
	if req.Prompt != "" {
		args = append(args, req.Prompt)
	}
	args = append(args, req.ExtraArgs...)
	return providers.CommandSpec{
		Path:    providers.CommandPath(req, "A3_CURSOR_BIN", "cursor-agent"),
		Args:    args,
		Env:     req.Env,
		Workdir: req.Workdir,
	}, nil
}
