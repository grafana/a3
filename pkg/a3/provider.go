package a3

import (
	"errors"
	"fmt"
	"os"
	"strings"

	providercmd "github.com/grafana/a3/pkg/a3/internal/providers"
	"github.com/grafana/a3/pkg/a3/internal/providers/claude"
	"github.com/grafana/a3/pkg/a3/internal/providers/codex"
	"github.com/grafana/a3/pkg/a3/internal/providers/cursor"
	"github.com/grafana/a3/pkg/a3/internal/providers/gemini"
	"github.com/grafana/a3/pkg/a3/internal/providers/opencode"
	"github.com/grafana/a3/pkg/a3/internal/providers/pi"
	"github.com/grafana/a3/pkg/a3/internal/providers/qwen"
	"github.com/grafana/a3/pkg/a3/internal/providers/testecho"
)

// CommandSpec is an exact process command supplied to EnqueueCommand.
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
	// ErrUnknownO11yBackend is returned when Request.O11y names a backend a3
	// does not know how to launch.
	ErrUnknownO11yBackend = errors.New("unknown o11y backend")
	// ErrO11yUnsupportedProvider is returned when Request.O11y is enabled for a
	// provider the selected backend cannot wrap.
	ErrO11yUnsupportedProvider = errors.New("o11y backend cannot wrap provider")
	// ErrO11yInvalidTag is returned when a Request.O11y.Tags entry is not a
	// key=value pair with a non-empty key.
	ErrO11yInvalidTag = errors.New("invalid o11y tag")
	// ErrO11yTagsWithoutWrap is returned when Request.O11y.Tags is set without
	// Request.O11y.Enabled, so the tags would have nowhere to go.
	ErrO11yTagsWithoutWrap = errors.New("o11y tags require o11y wrapping")
)

// buildCommand resolves a Request into the subprocess command a3 will start.
//
// Empty Workdir is resolved to the current working directory. Provider-native
// arguments and environment additions are preserved, and enabled o11y wrapping
// rewrites the command to launch through the selected backend.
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
	if len(req.O11y.Tags) > 0 && !req.O11y.Enabled {
		return CommandSpec{}, ErrO11yTagsWithoutWrap
	}
	spec, err := buildProviderCommand(req)
	if err != nil {
		return CommandSpec{}, err
	}
	if req.O11y.Enabled {
		return wrapWithO11y(spec, req.Provider, req.O11y)
	}
	return spec, nil
}

func buildProviderCommand(req Request) (CommandSpec, error) {
	providerReq := internalProviderRequest(req)
	switch req.Provider {
	case ProviderClaude:
		return publicCommandSpec(claude.Build(providerReq))
	case ProviderCodex:
		return publicCommandSpec(codex.Build(providerReq))
	case ProviderGemini:
		return publicCommandSpec(gemini.Build(providerReq))
	case ProviderCursor:
		return publicCommandSpec(cursor.Build(providerReq))
	case ProviderQwen:
		return publicCommandSpec(qwen.Build(providerReq))
	case ProviderOpencode:
		return publicCommandSpec(opencode.Build(providerReq))
	case ProviderPi:
		return publicCommandSpec(pi.Build(providerReq))
	case ProviderTestEcho:
		return publicCommandSpec(testecho.Build(providerReq))
	case "":
		return CommandSpec{}, fmt.Errorf("%w: empty", ErrUnknownProvider)
	default:
		return CommandSpec{}, fmt.Errorf("%w: %s", ErrUnknownProvider, req.Provider)
	}
}

func internalProviderRequest(req Request) providercmd.Request {
	extraArgs := append([]string(nil), req.ExtraArgs...)
	if req.Model != "" && req.Provider != ProviderCodex {
		extraArgs = append([]string{"--model", req.Model}, extraArgs...)
	}
	return providercmd.Request{
		CommandPath:  req.CommandPath,
		Prompt:       req.Prompt,
		Workdir:      req.Workdir,
		Conversation: func(provider string) (string, error) { return req.ConversationID.Get(Provider(provider)) },
		ExtraArgs:    extraArgs,
		Env:          req.Env,
	}
}

func validateRequestRuntimeOptions(req Request) error {
	if req.Provider != ProviderPi {
		if err := providercmd.RejectManagedArgs(req.ExtraArgs, "--model"); err != nil {
			return err
		}
	} else if req.Model != "" {
		if err := providercmd.RejectManagedArgs(req.ExtraArgs, "--model"); err != nil {
			return fmt.Errorf("Pi model set by both Request.Model and ExtraArgs: %w", err)
		}
	}
	if req.Sandbox == "" {
		return nil
	}
	if req.Provider != ProviderCodex {
		return fmt.Errorf("sandbox is only supported by the Codex runtime")
	}
	switch req.Sandbox {
	case SandboxReadOnly, SandboxWorkspaceWrite, SandboxDangerFullAccess:
		return nil
	default:
		return fmt.Errorf("unsupported codex sandbox %q", req.Sandbox)
	}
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

// wrapWithO11y rewrites a provider command to run under the selected o11y
// launcher. The launcher starts the underlying agent itself, so the agent
// binary path is replaced and the original arguments are forwarded after the
// `--` separator.
func wrapWithO11y(spec CommandSpec, provider Provider, cfg O11y) (CommandSpec, error) {
	backend := cfg.Backend
	if backend == "" {
		backend = O11yGrafanaAgent
	}
	if backend != O11yGrafanaAgent {
		return CommandSpec{}, fmt.Errorf("%w: %s", ErrUnknownO11yBackend, backend)
	}

	agent, ok := grafanaAgentO11yAgent(provider)
	if !ok {
		return CommandSpec{}, fmt.Errorf("%w: %s", ErrO11yUnsupportedProvider, provider)
	}
	args := []string{agent}
	for _, tag := range cfg.Tags {
		if !validO11yTag(tag) {
			return CommandSpec{}, fmt.Errorf("%w: %q (want key=value)", ErrO11yInvalidTag, tag)
		}
		args = append(args, "--tag", tag)
	}
	args = append(args, "--")
	args = append(args, spec.Args...)
	return CommandSpec{
		Path:    envOrDefault("A3_O11Y_BIN", "agento11y"),
		Args:    args,
		Env:     spec.Env,
		Workdir: spec.Workdir,
	}, nil
}

// validO11yTag reports whether tag is a key=value pair with a non-empty key.
// The value may be empty, matching the launcher tag parser.
func validO11yTag(tag string) bool {
	key, _, ok := strings.Cut(tag, "=")
	return ok && strings.TrimSpace(key) != ""
}

// grafanaAgentO11yAgent maps an a3 provider to the grafana/agento11y launcher
// agent name. The backend only knows a fixed set of agents; providers it cannot
// launch return ok=false.
func grafanaAgentO11yAgent(provider Provider) (string, bool) {
	switch provider {
	case ProviderClaude:
		return "claude", true
	case ProviderCodex:
		return "codex", true
	case ProviderOpencode:
		return "opencode", true
	case ProviderPi:
		return "pi", true
	default:
		return "", false
	}
}

func envOrDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
