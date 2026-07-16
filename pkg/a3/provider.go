package a3

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

type CommandSpec struct {
	Path    string
	Args    []string
	Env     []string
	Workdir string
}

var (
	ErrUnknownProvider = errors.New("unknown provider")
	// ErrSigilUnsupportedProvider is returned when Request.Sigil is set for a
	// provider the sigil launcher cannot wrap.
	ErrSigilUnsupportedProvider = errors.New("sigil cannot wrap provider")
	// ErrSigilInvalidTag is returned when a Request.SigilTags entry is not a
	// key=value pair with a non-empty key.
	ErrSigilInvalidTag = errors.New("invalid sigil tag")
	// ErrSigilTagsWithoutWrap is returned when Request.SigilTags is set without
	// Request.Sigil, so the tags would have nowhere to go.
	ErrSigilTagsWithoutWrap = errors.New("sigil tags require sigil wrapping")
)

func BuildCommand(req Request) (CommandSpec, error) {
	if req.Workdir == "" {
		workdir, err := os.Getwd()
		if err != nil {
			return CommandSpec{}, fmt.Errorf("get current workdir: %w", err)
		}
		req.Workdir = workdir
	}
	if len(req.SigilTags) > 0 && !req.Sigil {
		return CommandSpec{}, ErrSigilTagsWithoutWrap
	}
	spec, err := buildProviderCommand(req)
	if err != nil {
		return CommandSpec{}, err
	}
	if req.Sigil {
		return wrapWithSigil(spec, req.Provider, req.SigilTags)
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

// wrapWithSigil rewrites a provider command to run under the sigil launcher so
// the session is captured by Grafana AI Observability. The sigil launcher
// launches the underlying agent itself, so the agent binary path is replaced
// by the sigil binary and the original arguments are forwarded after the `--`
// separator sigil requires. sigil reads its SIGIL_* credentials from the
// inherited process environment (and ~/.config/sigil/config.env as a
// fallback), so no extra env plumbing is needed here.
func wrapWithSigil(spec CommandSpec, provider Provider, tags []string) (CommandSpec, error) {
	agent, ok := sigilAgent(provider)
	if !ok {
		return CommandSpec{}, fmt.Errorf("%w: %s", ErrSigilUnsupportedProvider, provider)
	}
	args := make([]string, 0, len(spec.Args)+2+2*len(tags))
	args = append(args, agent)
	for _, tag := range tags {
		if !validSigilTag(tag) {
			return CommandSpec{}, fmt.Errorf("%w: %q (want key=value)", ErrSigilInvalidTag, tag)
		}
		args = append(args, "--tag", tag)
	}
	args = append(args, "--")
	args = append(args, spec.Args...)
	return CommandSpec{
		Path:    envOrDefault("A3_SIGIL_BIN", "sigil"),
		Args:    args,
		Env:     spec.Env,
		Workdir: spec.Workdir,
	}, nil
}

// validSigilTag reports whether tag is a key=value pair with a non-empty key.
// The value may be empty, matching the sigil launcher's own tag parser.
func validSigilTag(tag string) bool {
	key, _, ok := strings.Cut(tag, "=")
	return ok && strings.TrimSpace(key) != ""
}

// sigilAgent maps an a3 provider to the sigil launcher agent name. The sigil
// launcher only knows a fixed set of agents; providers it cannot launch return
// ok=false.
func sigilAgent(provider Provider) (string, bool) {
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
		args = append(args, "--resume", conv)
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
