package pi

import (
	"fmt"
	"strings"

	"github.com/grafana/a3/pkg/a3/internal/providers"
)

// Build returns the Pi CLI command for req.
func Build(req providers.Request) (providers.CommandSpec, error) {
	for _, arg := range req.ExtraArgs {
		if arg == "--mode" || strings.HasPrefix(arg, "--mode=") || arg == "--print" || strings.HasPrefix(arg, "--print=") || arg == "-p" {
			return providers.CommandSpec{}, fmt.Errorf("pi transport flag %q is managed by a3", arg)
		}
	}
	args := []string{"--mode", "rpc"}
	conv, err := providers.LookupConversation(req, "pi")
	if err != nil {
		return providers.CommandSpec{}, err
	}
	if conv != "" {
		args = append(args, "--session", conv)
	}
	args = append(args, req.ExtraArgs...)
	return providers.CommandSpec{
		Path:    providers.CommandPath(req, "A3_PI_BIN", "pi"),
		Args:    args,
		Env:     req.Env,
		Workdir: req.Workdir,
	}, nil
}
