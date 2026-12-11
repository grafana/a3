// Package antigravity implements Antigravity CLI command construction.
//
// Managed Antigravity conversations run `agy acp`, an Agent Client Protocol
// agent, and are driven by the shared acp runtime.
//

package antigravity

import (
	"fmt"
	"os"
	"strings"

	"github.com/grafana/a3/internal/providers"
)

// Build returns the Antigravity CLI command for req.
//
// The prompt, resumed session, model, and mode travel over the Agent Client
// Protocol rather than argv, so caller arguments follow the acp subcommand.
func Build(req providers.Request) (providers.CommandSpec, error) {
	if err := rejectManagedArgs(req.ExtraArgs, "--stdio", "--worker", "--login", "-h", "--help"); err != nil {
		return providers.CommandSpec{}, err
	}
	args := []string{"acp"}
	args = append(args, req.ExtraArgs...)
	return providers.CommandSpec{
		Path:    commandPath(req),
		Args:    args,
		Env:     req.Env,
		Workdir: req.Workdir,
	}, nil
}

// PermissionTitle is the tool-call title of Antigravity's permission prompt
// for an MCP tool, for example "Run mcp_grafana-assistant_ping". Antigravity
// 1.5 sends no structured server or tool name in the prompt.
func PermissionTitle(server, tool string) string {
	return "Run mcp_" + server + "_" + tool
}

// QuestionTool is Antigravity's own question tool. Over ACP its call sends no
// request: it stays pending, the agent writes the questions as its reply and
// ends the prompt turn, and the next prompt is the answer, which completes
// the call. Antigravity titles the call QuestionToolTitle.
const (
	QuestionTool      = "ask_question"
	QuestionToolTitle = "Run " + QuestionTool
)

func commandPath(req providers.Request) string {
	if req.CommandPath != "" {
		return req.CommandPath
	}
	if value := os.Getenv("A3_ANTIGRAVITY_BIN"); value != "" {
		return value
	}
	return "agy"
}

func rejectManagedArgs(args []string, names ...string) error {
	for _, arg := range args {
		for _, name := range names {
			if arg == name || strings.HasPrefix(arg, name+"=") {
				return fmt.Errorf("provider transport flag %q is managed by a3", arg)
			}
		}
	}
	return nil
}
