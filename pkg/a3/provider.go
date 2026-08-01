package a3

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

// CommandSpec is the exact process command a Request resolves to.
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

// BuildCommand resolves a Request into the subprocess command a3 will start.
//
// Empty Workdir is resolved to the current working directory. Provider-native
// arguments and environment additions are preserved, and enabled o11y wrapping
// rewrites the command to launch through the selected backend.
func BuildCommand(req Request) (CommandSpec, error) {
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
	switch req.Provider {
	case ProviderClaude:
		return buildClaudeCommand(req)
	case ProviderCodex:
		return buildCodexCommand(req)
	case ProviderGemini:
		return buildGeminiCommand(req)
	case ProviderQwen:
		return buildQwenCommand(req)
	case ProviderOpencode:
		return buildOpencodeCommand(req)
	case ProviderPi:
		return buildPiCommand(req)
	case ProviderTestEcho:
		return buildTestEchoCommand(req)
	case "":
		return CommandSpec{}, fmt.Errorf("%w: empty", ErrUnknownProvider)
	default:
		return CommandSpec{}, fmt.Errorf("%w: %s", ErrUnknownProvider, req.Provider)
	}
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

func buildClaudeCommand(req Request) (CommandSpec, error) {
	args := []string{}
	if req.Prompt != "" {
		args = append(args, "-p", req.Prompt)
	}
	if conv, err := req.Conversation.Get(ProviderClaude); err != nil {
		return CommandSpec{}, err
	} else if conv != "" {
		args = append(args, "--resume", conv)
	}
	args = append(args, req.ExtraArgs...)
	return CommandSpec{Path: commandPath(req, "A3_CLAUDE_BIN", "claude"), Args: args, Env: req.Env, Workdir: req.Workdir}, nil
}

func buildCodexCommand(req Request) (CommandSpec, error) {
	args := []string{"exec"}
	if conv, err := req.Conversation.Get(ProviderCodex); err != nil {
		return CommandSpec{}, err
	} else if conv != "" {
		args = append(args, "resume", conv)
	}
	args = append(args, req.ExtraArgs...)
	if req.Prompt != "" {
		args = append(args, req.Prompt)
	}
	return CommandSpec{Path: commandPath(req, "A3_CODEX_BIN", "codex"), Args: args, Env: req.Env, Workdir: req.Workdir}, nil
}

func buildOpencodeCommand(req Request) (CommandSpec, error) {
	args := []string{"run"}
	if conv, err := req.Conversation.Get(ProviderOpencode); err != nil {
		return CommandSpec{}, err
	} else if conv != "" {
		args = append(args, "--session", conv)
	}
	args = append(args, req.ExtraArgs...)
	if req.Prompt != "" {
		args = append(args, req.Prompt)
	}
	return CommandSpec{Path: commandPath(req, "A3_OPENCODE_BIN", "opencode"), Args: args, Env: req.Env, Workdir: req.Workdir}, nil
}

func buildPiCommand(req Request) (CommandSpec, error) {
	for _, arg := range req.ExtraArgs {
		if arg == "--mode" || strings.HasPrefix(arg, "--mode=") || arg == "--print" || strings.HasPrefix(arg, "--print=") || arg == "-p" {
			return CommandSpec{}, fmt.Errorf("pi transport flag %q is managed by a3", arg)
		}
	}
	args := []string{"--mode", "rpc"}
	if conv, err := req.Conversation.Get(ProviderPi); err != nil {
		return CommandSpec{}, err
	} else if conv != "" {
		args = append(args, "--session", conv)
	}
	args = append(args, req.ExtraArgs...)
	return CommandSpec{Path: commandPath(req, "A3_PI_BIN", "pi"), Args: args, Env: req.Env, Workdir: req.Workdir}, nil
}

func buildGeminiCommand(req Request) (CommandSpec, error) {
	args := []string{}
	if req.Prompt != "" {
		args = append(args, "--prompt", req.Prompt)
	}
	args = append(args, req.ExtraArgs...)
	return CommandSpec{Path: commandPath(req, "A3_GEMINI_BIN", "gemini"), Args: args, Env: req.Env, Workdir: req.Workdir}, nil
}

func buildQwenCommand(req Request) (CommandSpec, error) {
	args := []string{}
	if conv, err := req.Conversation.Get(ProviderQwen); err != nil {
		return CommandSpec{}, err
	} else if conv != "" {
		args = append(args, "--resume", conv)
	}
	if req.Prompt != "" {
		args = append(args, "--prompt", req.Prompt)
	}
	args = append(args, req.ExtraArgs...)
	return CommandSpec{Path: commandPath(req, "A3_QWEN_BIN", "qwen"), Args: args, Env: req.Env, Workdir: req.Workdir}, nil
}

func buildTestEchoCommand(req Request) (CommandSpec, error) {
	mode := req.TestEchoMode
	if mode == "" {
		mode = "echo"
	}
	args := []string{mode}
	args = append(args, req.ExtraArgs...)
	return CommandSpec{Path: commandPath(req, "A3_TESTECHO_BIN", "a3-testecho"), Args: args, Env: req.Env, Workdir: req.Workdir}, nil
}

func commandPath(req Request, envKey, fallback string) string {
	if req.CommandPath != "" {
		return req.CommandPath
	}
	return envOrDefault(envKey, fallback)
}

func envOrDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
