package a3

import (
	"errors"
	"fmt"
	"os"
)

type CommandSpec struct {
	Path    string
	Args    []string
	Env     []string
	Workdir string
}

var ErrUnknownProvider = errors.New("unknown provider")

func BuildCommand(req Request) (CommandSpec, error) {
	if req.Workdir == "" {
		workdir, err := os.Getwd()
		if err != nil {
			return CommandSpec{}, fmt.Errorf("get current workdir: %w", err)
		}
		req.Workdir = workdir
	}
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
	case ProviderTestEcho:
		return buildTestEchoCommand(req)
	case "":
		return CommandSpec{}, fmt.Errorf("%w: empty", ErrUnknownProvider)
	default:
		return CommandSpec{}, fmt.Errorf("%w: %s", ErrUnknownProvider, req.Provider)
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
