package a3

import (
	"context"
	"os/exec"
)

// ProviderInfo describes whether a supported production provider executable is
// available on this machine.
type ProviderInfo struct {
	// Provider is the a3 provider name callers pass in Request.Provider.
	Provider Provider
	// Command is the executable name or explicit env override a3 looked up.
	Command string
	// Path is the resolved executable path when Available is true.
	Path string
	// Available reports whether Command resolved on PATH.
	Available bool
}

type providerExecutable struct {
	provider Provider
	envKey   string
	command  string
}

var productionProviderExecutables = []providerExecutable{
	{provider: Claude, envKey: "A3_CLAUDE_BIN", command: "claude"},
	{provider: Codex, envKey: "A3_CODEX_BIN", command: "codex"},
	{provider: Gemini, envKey: "A3_GEMINI_BIN", command: "gemini"},
	{provider: Cursor, envKey: "A3_CURSOR_BIN", command: "cursor-agent"},
	{provider: Qwen, envKey: "A3_QWEN_BIN", command: "qwen"},
	{provider: Opencode, envKey: "A3_OPENCODE_BIN", command: "opencode"},
	{provider: Pi, envKey: "A3_PI_BIN", command: "pi"},
	{provider: GrafanaAssistant, envKey: "A3_GCX_BIN", command: "gcx"},

	{provider: CursorSDK, envKey: "A3_CURSOR_SDK_NODE", command: "node"},
	{provider: Antigravity, envKey: "A3_ANTIGRAVITY_BIN", command: "agy"},
}

// DiscoverProviders reports the availability of every supported production
// agent provider in stable provider order. Missing executables are
// reported as unavailable entries instead of errors.
func DiscoverProviders(ctx context.Context) ([]ProviderInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	type result struct {
		index int
		info  ProviderInfo
	}

	results := make(chan result, len(productionProviderExecutables))
	for i, provider := range productionProviderExecutables {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		go func() {
			results <- result{index: i, info: discoverProvider(provider)}
		}()
	}

	infos := make([]ProviderInfo, len(productionProviderExecutables))
	for range productionProviderExecutables {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case result := <-results:
			infos[result.index] = result.info
		}
	}
	return infos, nil
}

func discoverProvider(provider providerExecutable) ProviderInfo {
	command := envOrDefault(provider.envKey, provider.command)
	path, err := exec.LookPath(command)
	return ProviderInfo{
		Provider:  provider.provider,
		Command:   command,
		Path:      path,
		Available: err == nil,
	}
}
