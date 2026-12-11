package a3

import (
	"errors"
	"fmt"
	"os"
	"strings"

	providercmd "github.com/grafana/a3/internal/providers"
	"github.com/grafana/a3/internal/providers/antigravity"
	"github.com/grafana/a3/internal/providers/claude"
	"github.com/grafana/a3/internal/providers/codex"
	"github.com/grafana/a3/internal/providers/cursor"
	"github.com/grafana/a3/internal/providers/cursorsdk"
	"github.com/grafana/a3/internal/providers/gemini"
	"github.com/grafana/a3/internal/providers/grafanaassistant"
	"github.com/grafana/a3/internal/providers/opencode"
	"github.com/grafana/a3/internal/providers/pi"
	"github.com/grafana/a3/internal/providers/qwen"
	"github.com/grafana/a3/internal/providers/testecho"
	codexoptions "github.com/grafana/a3/pkg/codex"
	cursorsdkoptions "github.com/grafana/a3/pkg/cursorsdk"
)

// CommandSpec is an exact process command supplied to StartCommand.
//
// Path is the executable a3 starts. Args exclude argv[0]. Env entries are
// KEY=value additions passed to the child process, and Workdir is the child
// process working directory.
type CommandSpec struct {
	// Path is the executable path a3 starts.
	Path string
	// Args are command arguments excluding argv[0].
	Args []string
	// Env contains KEY=value additions for the child environment.
	Env []string
	// Workdir is the child process working directory.
	Workdir string
}

var (
	// ErrUnknownProvider is returned when Request.Provider is empty or not one
	// of the supported provider constants.
	ErrUnknownProvider = errors.New("unknown provider")
)

// buildCommand resolves a Request into the subprocess command a3 will start.
//
// Empty Workdir is resolved to the current working directory. Provider-native
// arguments and environment additions are preserved. Request instrumentation
// is applied later, immediately before process launch.
func buildCommand(req Request) (CommandSpec, error) {
	if err := validateRequestRuntimeOptions(req); err != nil {
		return CommandSpec{}, err
	}
	if req.Workdir == "" {
		workdir, err := os.Getwd()
		if err != nil {
			return CommandSpec{}, fmt.Errorf("get current workdir: %w", err)
		}
		req.Workdir = workdir
	}
	return buildProviderCommand(req)
}

func buildProviderCommand(req Request) (CommandSpec, error) {
	providerReq := internalProviderRequest(req)
	switch req.Provider {
	case Claude:
		return publicCommandSpec(claude.Build(providerReq))
	case Codex:
		return publicCommandSpec(codex.Build(providerReq))
	case Gemini:
		return publicCommandSpec(gemini.Build(providerReq))
	case Cursor:
		return publicCommandSpec(cursor.Build(providerReq))
	case Qwen:
		return publicCommandSpec(qwen.Build(providerReq))
	case Opencode:
		return publicCommandSpec(opencode.Build(providerReq))
	case Pi:
		return publicCommandSpec(pi.Build(providerReq))
	case GrafanaAssistant:
		return publicCommandSpec(grafanaassistant.Build(providerReq))
	case Antigravity:
		return publicCommandSpec(antigravity.Build(providerReq))
	case CursorSDK:
		return publicCommandSpec(cursorsdk.Build(providerReq))
	case TestEcho:
		return publicCommandSpec(testecho.Build(providerReq))
	case "":
		return CommandSpec{}, fmt.Errorf("%w: empty", ErrUnknownProvider)
	default:
		return CommandSpec{}, fmt.Errorf("%w: %s", ErrUnknownProvider, req.Provider)
	}
}

// usesACP reports whether a3 drives this provider through the Agent Client
// Protocol rather than a one-way structured output stream.
func usesACP(provider Provider) bool {
	switch provider {
	case Gemini, Cursor, Qwen, Opencode, Antigravity:
		return true
	default:
		return false
	}
}

func internalProviderRequest(req Request) providercmd.Request {
	extraArgs := append([]string(nil), req.ExtraArgs...)
	// Codex, the Cursor SDK worker and the ACP providers select their model
	// over their own protocol.
	if req.Model != "" && req.Provider != Codex && req.Provider != CursorSDK && req.Provider != GrafanaAssistant && !usesACP(req.Provider) {
		extraArgs = append([]string{"--model", req.Model}, extraArgs...)
	}
	return providercmd.Request{
		CommandPath:  req.CommandPath,
		Prompt:       req.Prompt,
		Workdir:      req.Workdir,
		Continuation: string(req.Continuation),
		ExtraArgs:    extraArgs,
		Env:          req.Env,
	}
}

func validateRequestRuntimeOptions(req Request) error {
	if req.Provider == CursorSDK {
		switch req.CursorSDK.Sandbox {
		case cursorsdkoptions.SandboxDefault, cursorsdkoptions.SandboxEnabled, cursorsdkoptions.SandboxDisabled:
		default:
			return fmt.Errorf("unsupported cursor-sdk sandbox %q", req.CursorSDK.Sandbox)
		}
		if (req.CursorSDK.LocalNetwork || req.CursorSDK.AutoReview) && req.CursorSDK.Sandbox != cursorsdkoptions.SandboxEnabled {
			return errors.New("cursor-sdk LocalNetwork and AutoReview require an explicitly enabled sandbox")
		}
	}
	if req.Provider == GrafanaAssistant && req.Model != "" {
		return errors.New("grafana-assistant does not support model selection")
	}
	if permissionAutoreplyEnabled(req.PermissionAutoreply) && req.Provider == Claude {
		if arg := claudePermissionPromptSuppressingArg(req.ExtraArgs); arg != "" {
			return fmt.Errorf("Claude argument %q suppresses the permission prompt channel required by permission autoreply", arg)
		}
	}
	if req.Provider != Pi {
		if err := rejectManagedArgs(req.ExtraArgs, "--model"); err != nil {
			return err
		}
	} else if req.Model != "" {
		if err := rejectManagedArgs(req.ExtraArgs, "--model"); err != nil {
			return fmt.Errorf("Pi model set by both Request.Model and ExtraArgs: %w", err)
		}
	}
	if err := validateCodexApprovals(req); err != nil {
		return err
	}
	if err := validatePiOptions(req); err != nil {
		return err
	}
	if req.Codex.Sandbox == "" {
		return nil
	}
	if req.Provider != Codex {
		return fmt.Errorf("sandbox is only supported by the Codex runtime")
	}
	switch req.Codex.Sandbox {
	case codexoptions.SandboxReadOnly, codexoptions.SandboxWorkspaceWrite, codexoptions.SandboxDangerFullAccess:
		return nil
	default:
		return fmt.Errorf("unsupported codex sandbox %q", req.Codex.Sandbox)
	}
}

func claudePermissionPromptSuppressingArg(args []string) string {
	for i, arg := range args {
		if arg == "--dangerously-skip-permissions" || strings.HasPrefix(arg, "--dangerously-skip-permissions=") {
			return arg
		}
		if strings.HasPrefix(arg, "--permission-mode=") {
			_, value, _ := strings.Cut(arg, "=")
			if value == "bypassPermissions" || value == "dontAsk" {
				return arg
			}
		}
		if arg == "--permission-mode" && i+1 < len(args) {
			value := args[i+1]
			if value == "bypassPermissions" || value == "dontAsk" {
				return arg + " " + value
			}
		}
	}
	return ""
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

func publicCommandSpec(spec providercmd.CommandSpec, err error) (CommandSpec, error) {
	if err != nil {
		return CommandSpec{}, err
	}
	return CommandSpec{
		Path:    spec.Path,
		Args:    spec.Args,
		Env:     spec.Env,
		Workdir: spec.Workdir,
	}, nil
}

func envOrDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
