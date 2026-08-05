package gemini

import (
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/grafana/a3/internal/providers"
)

// ApplySkillPolicy writes a temporary supplemental Gemini policy and appends
// its process-local --policy path. The rule only controls model tool calls, so
// callers must explicitly opt in to model-only enforcement.
func ApplySkillPolicy(
	spec providers.CommandSpec,
	policy providers.SkillPolicy,
) (providers.CommandSpec, func(), error) {
	if policy.Mode == "" {
		return spec, nil, nil
	}
	if !policy.AllowModelOnly {
		return providers.CommandSpec{}, nil, fmt.Errorf("%w: Gemini skill policy requires AllowModelOnly", providers.ErrSkillPolicyUnsupported)
	}

	names, err := geminiSkillNames(policy.Skills)
	if err != nil {
		return providers.CommandSpec{}, nil, err
	}
	var argsPattern string
	switch policy.Mode {
	case "none":
		if len(names) != 0 {
			return providers.CommandSpec{}, nil, fmt.Errorf("%w: Gemini none policy cannot name skills", providers.ErrSkillPolicyUnsupported)
		}
	case "only":
		argsPattern = `^\{"name":"(?!(?:` + strings.Join(names, "|") + `)"\}$).+"\}$`
	case "except":
		argsPattern = `^\{"name":"(?:` + strings.Join(names, "|") + `)"\}$`
	default:
		return providers.CommandSpec{}, nil, fmt.Errorf("%w: unsupported Gemini skill mode %q", providers.ErrSkillPolicyUnsupported, policy.Mode)
	}

	var contents strings.Builder
	contents.WriteString("[[rule]]\n")
	contents.WriteString("toolName = \"activate_skill\"\n")
	if argsPattern != "" {
		contents.WriteString("argsPattern = '")
		contents.WriteString(argsPattern)
		contents.WriteString("'\n")
	}
	contents.WriteString("decision = \"deny\"\n")
	contents.WriteString("priority = 999\n")

	file, err := os.CreateTemp("", "a3-gemini-skills-*.toml")
	if err != nil {
		return providers.CommandSpec{}, nil, fmt.Errorf("create Gemini skill policy: %w", err)
	}
	path := file.Name()
	remove := func() { _ = os.Remove(path) }
	if _, err := file.WriteString(contents.String()); err != nil {
		_ = file.Close()
		remove()
		return providers.CommandSpec{}, nil, fmt.Errorf("write Gemini skill policy: %w", err)
	}
	if err := file.Close(); err != nil {
		remove()
		return providers.CommandSpec{}, nil, fmt.Errorf("close Gemini skill policy: %w", err)
	}
	var once sync.Once
	cleanup := func() { once.Do(remove) }
	spec.Args = append(spec.Args, "--policy", path)
	return spec, cleanup, nil
}

func geminiSkillNames(refs []providers.SkillRef) ([]string, error) {
	names := make([]string, 0, len(refs))
	seen := make(map[string]struct{}, len(refs))
	for index, ref := range refs {
		name := strings.TrimSpace(ref.Name)
		if name == "" {
			return nil, fmt.Errorf("%w: Gemini skill reference %d requires a name because no structured catalog is available", providers.ErrSkillPolicyUnsupported, index)
		}
		if strings.ContainsRune(name, '\'') {
			return nil, fmt.Errorf("%w: Gemini skill name %q cannot be represented safely", providers.ErrSkillPolicyUnsupported, name)
		}
		name = regexp.QuoteMeta(name)
		if _, exists := seen[name]; exists {
			continue
		}
		seen[name] = struct{}{}
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}
