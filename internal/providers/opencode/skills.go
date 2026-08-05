package opencode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"

	"github.com/grafana/a3/internal/providers"
)

const configContentEnv = "OPENCODE_CONFIG_CONTENT"

var errDebugSkillUnsupported = errors.New("OpenCode structured debug skill command is unsupported")

type skillInspectionDependencies struct {
	executable func(context.Context, string, string, []string) (providers.SkillInspection, error)
	debug      func(context.Context, providers.CommandSpec) ([]byte, []byte, error)
}

// InspectSkills retrieves OpenCode's structured debug skill catalog.
func InspectSkills(
	ctx context.Context,
	req providers.SkillInspectionRequest,
) (providers.SkillInspection, error) {
	return inspectSkills(ctx, req, skillInspectionDependencies{
		executable: providers.InspectExecutable,
		debug:      runDebugSkill,
	})
}

func inspectSkills(
	ctx context.Context,
	req providers.SkillInspectionRequest,
	deps skillInspectionDependencies,
) (providers.SkillInspection, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return providers.SkillInspection{}, err
	}
	command := commandPath(providers.Request{CommandPath: req.CommandPath}, "A3_OPENCODE_BIN", "opencode")
	inspection, err := deps.executable(ctx, command, req.Workdir, req.Env)
	if err != nil {
		return providers.SkillInspection{}, fmt.Errorf("inspect OpenCode executable: %w", err)
	}
	inspection.Support = unsupportedSkillSupport()
	spec := providers.CommandSpec{
		Path: inspection.Path, Args: []string{"debug", "skill"},
		Env: append([]string(nil), req.Env...), Workdir: req.Workdir,
	}
	stdout, stderr, err := deps.debug(ctx, spec)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return providers.SkillInspection{}, ctxErr
		}
		if errors.Is(err, errDebugSkillUnsupported) {
			inspection.Diagnostics = append(inspection.Diagnostics, providers.SkillDiagnostic{
				Message: "OpenCode structured debug skill command is unavailable",
			})
			return inspection, nil
		}
		if detail := strings.TrimSpace(string(stderr)); detail != "" {
			return providers.SkillInspection{}, fmt.Errorf("inspect OpenCode skills: %w (stderr: %s)", err, detail)
		}
		return providers.SkillInspection{}, fmt.Errorf("inspect OpenCode skills: %w", err)
	}

	var native []struct {
		Name        *string `json:"name"`
		Description string  `json:"description"`
		Location    *string `json:"location"`
		Content     string  `json:"content"`
	}
	if err := json.Unmarshal(stdout, &native); err != nil {
		return providers.SkillInspection{}, fmt.Errorf("decode OpenCode debug skill response: %w", err)
	}
	inspection.Support = providers.SkillSupport{
		Catalog:     providers.SkillCatalogComplete,
		DisableAll:  providers.SkillEnforcementModelOnly,
		SelectOnly:  providers.SkillEnforcementModelOnly,
		DisableSome: providers.SkillEnforcementModelOnly,
		Activity:    providers.SkillActivityNative,
	}
	for index, skill := range native {
		switch {
		case skill.Name == nil || strings.TrimSpace(*skill.Name) == "":
			return providers.SkillInspection{}, fmt.Errorf("decode OpenCode debug skill response: skill %d missing name", index)
		case skill.Location == nil || strings.TrimSpace(*skill.Location) == "":
			return providers.SkillInspection{}, fmt.Errorf("decode OpenCode debug skill response: skill %d missing location", index)
		}
		inspection.Skills = append(inspection.Skills, providers.Skill{
			Name:        *skill.Name,
			Description: skill.Description,
			Location:    *skill.Location,
		})
	}
	sort.SliceStable(inspection.Skills, func(left, right int) bool {
		if inspection.Skills[left].Name == inspection.Skills[right].Name {
			return inspection.Skills[left].Location < inspection.Skills[right].Location
		}
		return inspection.Skills[left].Name < inspection.Skills[right].Name
	})
	if warning := strings.TrimSpace(string(stderr)); warning != "" {
		inspection.Diagnostics = append(inspection.Diagnostics, providers.SkillDiagnostic{Message: warning})
	}
	return inspection, nil
}

func unsupportedSkillSupport() providers.SkillSupport {
	return providers.SkillSupport{
		Catalog:     providers.SkillCatalogUnsupported,
		DisableAll:  providers.SkillEnforcementUnsupported,
		SelectOnly:  providers.SkillEnforcementUnsupported,
		DisableSome: providers.SkillEnforcementUnsupported,
		Activity:    providers.SkillActivityUnsupported,
	}
}

func runDebugSkill(
	ctx context.Context,
	spec providers.CommandSpec,
) ([]byte, []byte, error) {
	cmd := exec.CommandContext(ctx, spec.Path, spec.Args...)
	cmd.Dir = spec.Workdir
	if len(spec.Env) > 0 {
		cmd.Env = append(os.Environ(), spec.Env...)
	}
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil && unsupportedCommandOutput(stdout.String()+"\n"+stderr.String(), "debug", "skill") {
		err = fmt.Errorf("%w: %v", errDebugSkillUnsupported, err)
	}
	return stdout.Bytes(), stderr.Bytes(), err
}

// unsupportedCommandOutput is deliberately narrower than treating an exit
// status as feature absence. It identifies the command parser's explicit
// unknown-command response; configuration, loader, and runtime failures stay
// hard inspection errors.
func unsupportedCommandOutput(output string, commands ...string) bool {
	output = strings.ToLower(output)
	mentionsCommand := false
	for _, command := range commands {
		if strings.Contains(output, strings.ToLower(command)) {
			mentionsCommand = true
			break
		}
	}
	if !mentionsCommand {
		return false
	}
	return strings.Contains(output, "unknown command") ||
		strings.Contains(output, "unknown subcommand")
}

// ApplySkillPolicy adds OpenCode's process-local permission configuration.
// The permission controls model access to the skill tool; direct invocation is
// why inspection advertises model-only rather than exact enforcement.
func ApplySkillPolicy(
	spec providers.CommandSpec,
	policy providers.SkillPolicy,
	catalog []providers.Skill,
) (providers.CommandSpec, error) {
	if policy.Mode == "" {
		return spec, nil
	}
	if !policy.AllowModelOnly {
		return providers.CommandSpec{}, fmt.Errorf("%w: OpenCode skill permissions require AllowModelOnly", providers.ErrSkillPolicyUnsupported)
	}

	var skillPermission any
	switch policy.Mode {
	case "none":
		skillPermission = "deny"
	case "only", "except":
		resolved, err := resolvePolicySkills(policy.Skills, catalog)
		if err != nil {
			return providers.CommandSpec{}, err
		}
		if err := validateNamePermissions(resolved, catalog); err != nil {
			return providers.CommandSpec{}, err
		}
		permission := make(map[string]string, len(resolved)+1)
		if policy.Mode == "only" {
			permission["*"] = "deny"
			for _, skill := range resolved {
				permission[skill.Name] = "allow"
			}
		} else {
			permission["*"] = "allow"
			for _, skill := range resolved {
				permission[skill.Name] = "deny"
			}
		}
		skillPermission = permission
	default:
		return providers.CommandSpec{}, fmt.Errorf("%w: unsupported OpenCode skill mode %q", providers.ErrSkillPolicyUnsupported, policy.Mode)
	}

	config, err := currentConfigContent(spec.Env)
	if err != nil {
		return providers.CommandSpec{}, err
	}
	permission, ok := config["permission"].(map[string]any)
	if config["permission"] != nil && !ok {
		return providers.CommandSpec{}, fmt.Errorf("%w: OpenCode %s permission is not an object", providers.ErrSkillPolicyUnsupported, configContentEnv)
	}
	if permission == nil {
		permission = make(map[string]any)
		config["permission"] = permission
	}
	if _, exists := permission["skill"]; exists {
		return providers.CommandSpec{}, fmt.Errorf("%w: typed OpenCode policy conflicts with native permission.skill", providers.ErrSkillPolicyUnsupported)
	}
	permission["skill"] = skillPermission
	encoded, err := json.Marshal(config)
	if err != nil {
		return providers.CommandSpec{}, fmt.Errorf("encode OpenCode process-local config: %w", err)
	}
	spec.Env = replaceEnv(spec.Env, configContentEnv, string(encoded))
	return spec, nil
}

func currentConfigContent(env []string) (map[string]any, error) {
	raw := os.Getenv(configContentEnv)
	for _, entry := range env {
		key, value, ok := strings.Cut(entry, "=")
		if ok && key == configContentEnv {
			raw = value
		}
	}
	if strings.TrimSpace(raw) == "" {
		return make(map[string]any), nil
	}
	var config map[string]any
	if err := json.Unmarshal([]byte(raw), &config); err != nil {
		return nil, fmt.Errorf("%w: decode OpenCode %s: %v", providers.ErrSkillPolicyUnsupported, configContentEnv, err)
	}
	if config == nil {
		return nil, fmt.Errorf("%w: OpenCode %s must contain an object", providers.ErrSkillPolicyUnsupported, configContentEnv)
	}
	return config, nil
}

func replaceEnv(env []string, key, value string) []string {
	out := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if entryKey, _, ok := strings.Cut(entry, "="); ok && entryKey == key {
			continue
		}
		out = append(out, entry)
	}
	return append(out, key+"="+value)
}

func resolvePolicySkills(
	refs []providers.SkillRef,
	catalog []providers.Skill,
) ([]providers.Skill, error) {
	resolved := make([]providers.Skill, 0, len(refs))
	seen := make(map[string]struct{})
	for index, ref := range refs {
		var matches []providers.Skill
		for _, skill := range catalog {
			if ref.Name != "" && skill.Name != ref.Name {
				continue
			}
			if ref.Location != "" && skill.Location != ref.Location {
				continue
			}
			matches = append(matches, skill)
		}
		if len(matches) != 1 {
			reason := "missing"
			if len(matches) > 1 {
				reason = "ambiguous"
			}
			return nil, fmt.Errorf("%w: OpenCode skill reference %d is %s", providers.ErrSkillPolicyUnsupported, index, reason)
		}
		identity := matches[0].Name + "\x00" + matches[0].Location
		if _, exists := seen[identity]; exists {
			continue
		}
		seen[identity] = struct{}{}
		resolved = append(resolved, matches[0])
	}
	return resolved, nil
}

func validateNamePermissions(resolved, catalog []providers.Skill) error {
	selected := make(map[string]struct{}, len(resolved))
	for _, skill := range resolved {
		selected[skill.Name+"\x00"+skill.Location] = struct{}{}
	}

	checkedNames := make(map[string]struct{}, len(resolved))
	for _, skill := range resolved {
		if _, checked := checkedNames[skill.Name]; checked {
			continue
		}
		checkedNames[skill.Name] = struct{}{}

		total := 0
		selectedCount := 0
		for _, candidate := range catalog {
			if candidate.Name != skill.Name {
				continue
			}
			total++
			if _, ok := selected[candidate.Name+"\x00"+candidate.Location]; ok {
				selectedCount++
			}
		}
		if selectedCount != total {
			return fmt.Errorf(
				"%w: OpenCode permissions cannot distinguish duplicate skill name %q by location",
				providers.ErrSkillPolicyUnsupported,
				skill.Name,
			)
		}
	}
	return nil
}

var _ providers.SkillInspector = providers.SkillInspectorFunc(InspectSkills)
