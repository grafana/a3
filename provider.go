package a3

import (
	"errors"
	"fmt"
	"os"
	"strings"

	providercmd "github.com/grafana/a3/internal/providers"
	"github.com/grafana/a3/internal/providers/claude"
	"github.com/grafana/a3/internal/providers/codex"
	"github.com/grafana/a3/internal/providers/cursor"
	"github.com/grafana/a3/internal/providers/gemini"
	"github.com/grafana/a3/internal/providers/opencode"
	"github.com/grafana/a3/internal/providers/pi"
	"github.com/grafana/a3/internal/providers/qwen"
	"github.com/grafana/a3/internal/providers/testecho"
	codexoptions "github.com/grafana/a3/pkg/codex"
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
	var spec providercmd.CommandSpec
	var err error
	switch req.Provider {
	case Claude:
		spec, err = claude.Build(providerReq)
	case Codex:
		spec, err = codex.Build(providerReq)
	case Gemini:
		spec, err = gemini.Build(providerReq)
	case Cursor:
		spec, err = cursor.Build(providerReq)
	case Qwen:
		spec, err = qwen.Build(providerReq)
	case Opencode:
		spec, err = opencode.Build(providerReq)
	case Pi:
		spec, err = pi.Build(providerReq)
	case TestEcho:
		spec, err = testecho.Build(providerReq)
	case "":
		return CommandSpec{}, fmt.Errorf("%w: empty", ErrUnknownProvider)
	default:
		return CommandSpec{}, fmt.Errorf("%w: %s", ErrUnknownProvider, req.Provider)
	}
	if errors.Is(err, providercmd.ErrSkillPolicyUnsupported) {
		return CommandSpec{}, fmt.Errorf(
			"%s skill policy mode %s: %w: %v",
			req.Provider,
			req.Skills.Mode,
			ErrSkillPolicyUnsupported,
			err,
		)
	}
	return publicCommandSpec(spec, err)
}

func internalProviderRequest(req Request) providercmd.Request {
	extraArgs := append([]string(nil), req.ExtraArgs...)
	if req.Model != "" && req.Provider != Codex {
		extraArgs = append([]string{"--model", req.Model}, extraArgs...)
	}
	providerReq := providercmd.Request{
		CommandPath:  req.CommandPath,
		Prompt:       req.Prompt,
		Workdir:      req.Workdir,
		Continuation: string(req.Continuation),
		ExtraArgs:    extraArgs,
		Env:          req.Env,
	}
	providerReq.Skills = providercmd.SkillPolicy{
		Mode:           internalSkillMode(req.Skills.Mode),
		Skills:         append([]string(nil), req.Skills.Skills...),
		ExtraRoots:     append([]string(nil), req.Skills.ExtraRoots...),
		AllowModelOnly: req.Skills.AllowModelOnly,
	}
	return providerReq
}

// internalSkillMode maps the public mode to the internal DTO label. Default
// stays the empty string so the internal policy zero value keeps meaning
// "preserve provider behavior".
func internalSkillMode(mode SkillMode) string {
	if mode == SkillModeDefault {
		return ""
	}
	return mode.String()
}

func validateRequestRuntimeOptions(req Request) error {
	if err := validateSkillPolicy(req.Skills); err != nil {
		return err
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
