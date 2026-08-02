package providers

import (
	"fmt"
	"os"
	"strings"
)

// ConversationLookup returns the continuation token for a provider, when one
// is present.
type ConversationLookup func(provider string) (string, error)

// Request is the provider-neutral input needed to build a CLI command.
type Request struct {
	CommandPath  string
	Prompt       string
	Workdir      string
	Conversation ConversationLookup
	ExtraArgs    []string
	Env          []string
	TestEchoMode string
}

// CommandSpec is the process command built by an internal provider package.
type CommandSpec struct {
	Path    string
	Args    []string
	Env     []string
	Workdir string
}

// LookupConversation returns the continuation token for provider.
func LookupConversation(req Request, provider string) (string, error) {
	if req.Conversation == nil {
		return "", nil
	}
	return req.Conversation(provider)
}

// CommandPath chooses an explicit command path, an environment override, or the
// provider default command name.
func CommandPath(req Request, envKey, fallback string) string {
	if req.CommandPath != "" {
		return req.CommandPath
	}
	return envOrDefault(envKey, fallback)
}

// RejectManagedArgs rejects provider-native arguments whose value is owned by
// a3's structured runtime. Both --flag value and --flag=value forms match.
func RejectManagedArgs(args []string, names ...string) error {
	for _, arg := range args {
		for _, name := range names {
			if arg == name || strings.HasPrefix(arg, name+"=") {
				return fmt.Errorf("provider transport flag %q is managed by a3", arg)
			}
		}
	}
	return nil
}

func envOrDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
