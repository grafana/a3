package pi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/grafana/a3/internal/providers"
)

type skillInspectionDependencies struct {
	executable func(context.Context, string, string, []string) (providers.SkillInspection, error)
	commands   func(context.Context, providers.CommandSpec) ([]Command, []providers.SkillDiagnostic, error)
	probe      func() (skillFeatureProbe, error)
}

type skillFeatureProbe struct {
	root    string
	skills  []providers.Skill
	cleanup func() error
}

var errSkillFlagsUnsupported = errors.New("Pi skill flags are unsupported")

// InspectSkills starts a short-lived Pi RPC process and reads its structured
// get_commands registry without submitting a prompt.
func InspectSkills(
	ctx context.Context,
	req providers.SkillInspectionRequest,
) (providers.SkillInspection, error) {
	return inspectSkills(ctx, req, skillInspectionDependencies{
		executable: providers.InspectExecutable,
		commands:   inspectRPCCommands,
		probe:      newSkillFeatureProbe,
	})
}

func inspectSkills(
	ctx context.Context,
	req providers.SkillInspectionRequest,
	deps skillInspectionDependencies,
) (_ providers.SkillInspection, resultErr error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return providers.SkillInspection{}, err
	}
	command := commandPath(providers.Request{CommandPath: req.CommandPath}, "A3_PI_BIN", "pi")
	inspection, err := deps.executable(ctx, command, req.Workdir, req.Env)
	if err != nil {
		return providers.SkillInspection{}, fmt.Errorf("inspect Pi executable: %w", err)
	}
	inspection.Support = unsupportedSkillSupport()
	spec, err := Build(providers.Request{
		CommandPath: inspection.Path,
		Workdir:     req.Workdir,
		Env:         append([]string(nil), req.Env...),
	})
	if err != nil {
		return providers.SkillInspection{}, fmt.Errorf("build Pi skill inspector: %w", err)
	}
	commands, diagnostics, err := deps.commands(ctx, spec)
	if errors.Is(err, ErrGetCommandsUnsupported) {
		inspection.Diagnostics = append(inspection.Diagnostics, providers.SkillDiagnostic{
			Message: err.Error(),
		})
		return inspection, nil
	}
	if err != nil {
		return providers.SkillInspection{}, fmt.Errorf("inspect Pi skills: %w", err)
	}
	skills, err := catalogSkills(commands)
	if err != nil {
		return providers.SkillInspection{}, fmt.Errorf("inspect Pi skills: %w", err)
	}
	inspection.Support.Catalog = providers.SkillCatalogComplete
	inspection.Skills = skills
	inspection.Diagnostics = append(inspection.Diagnostics, diagnostics...)

	probeFactory := deps.probe
	if probeFactory == nil {
		probeFactory = newSkillFeatureProbe
	}
	probe, err := probeFactory()
	if err != nil {
		return providers.SkillInspection{}, fmt.Errorf("create Pi skill feature probe: %w", err)
	}
	if probe.cleanup != nil {
		defer func() {
			if err := probe.cleanup(); err != nil {
				resultErr = errors.Join(resultErr, fmt.Errorf("remove Pi skill feature probe: %w", err))
			}
		}()
	}

	noneSpec := cloneCommandSpec(spec)
	noneSpec.Args = append(noneSpec.Args, "--no-skills")
	noneSupported, diagnostics, err := probeSkillRegistry(
		ctx,
		deps.commands,
		noneSpec,
		[]providers.Skill{},
		"--no-skills",
	)
	if err != nil {
		return providers.SkillInspection{}, err
	}
	inspection.Diagnostics = append(inspection.Diagnostics, diagnostics...)
	if noneSupported {
		inspection.Support.DisableAll = providers.SkillEnforcementExact
	}

	selectionSpec := cloneCommandSpec(spec)
	selectionSpec.Args = append(selectionSpec.Args, "--no-skills")
	for _, skill := range probe.skills {
		selectionSpec.Args = append(selectionSpec.Args, "--skill", skill.Location)
	}
	selectionSupported, diagnostics, err := probeSkillRegistry(
		ctx,
		deps.commands,
		selectionSpec,
		probe.skills,
		"--no-skills with repeated --skill",
	)
	if err != nil {
		return providers.SkillInspection{}, err
	}
	inspection.Diagnostics = append(inspection.Diagnostics, diagnostics...)
	if selectionSupported {
		inspection.Support.SelectOnly = providers.SkillEnforcementExact
		inspection.Support.DisableSome = providers.SkillEnforcementExact
	}

	extraRootSpec := cloneCommandSpec(spec)
	extraRootSpec.Args = append(extraRootSpec.Args, "--skill", probe.root)
	extraRootExpected := append(append([]providers.Skill(nil), skills...), probe.skills...)
	extraRootsSupported, diagnostics, err := probeSkillRegistry(
		ctx,
		deps.commands,
		extraRootSpec,
		extraRootExpected,
		"additive --skill root",
	)
	if err != nil {
		return providers.SkillInspection{}, err
	}
	inspection.Diagnostics = append(inspection.Diagnostics, diagnostics...)
	inspection.Support.ExtraRoots = extraRootsSupported
	return inspection, nil
}

func cloneCommandSpec(spec providers.CommandSpec) providers.CommandSpec {
	spec.Args = append([]string(nil), spec.Args...)
	spec.Env = append([]string(nil), spec.Env...)
	return spec
}

func probeSkillRegistry(
	ctx context.Context,
	commands func(context.Context, providers.CommandSpec) ([]Command, []providers.SkillDiagnostic, error),
	spec providers.CommandSpec,
	expected []providers.Skill,
	capability string,
) (bool, []providers.SkillDiagnostic, error) {
	actual, diagnostics, err := commands(ctx, spec)
	if errors.Is(err, errSkillFlagsUnsupported) {
		diagnostics = append(diagnostics, providers.SkillDiagnostic{
			Message: fmt.Sprintf("Pi %s feature probe is unsupported: %v", capability, err),
		})
		return false, diagnostics, nil
	}
	if err != nil {
		return false, nil, fmt.Errorf("probe Pi %s support: %w", capability, err)
	}
	if _, err := catalogSkills(actual); err != nil {
		return false, nil, fmt.Errorf("probe Pi %s support: %w", capability, err)
	}
	if err := VerifySkillRegistry(actual, expected); err != nil {
		diagnostics = append(diagnostics, providers.SkillDiagnostic{
			Message: fmt.Sprintf("Pi %s feature probe did not produce the expected registry: %v", capability, err),
		})
		return false, diagnostics, nil
	}
	return true, diagnostics, nil
}

func newSkillFeatureProbe() (skillFeatureProbe, error) {
	root, err := os.MkdirTemp("", "a3-pi-skills-")
	if err != nil {
		return skillFeatureProbe{}, err
	}
	probe := skillFeatureProbe{
		root:    root,
		cleanup: func() error { return os.RemoveAll(root) },
	}
	prefix := filepath.Base(root)
	for _, suffix := range []string{"one", "two"} {
		name := prefix + "-" + suffix
		dir := filepath.Join(root, name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			return skillFeatureProbe{}, cleanupSkillFeatureProbe(probe, err)
		}
		location := filepath.Join(dir, "SKILL.md")
		content := fmt.Sprintf(
			"---\nname: %s\ndescription: Temporary a3 Pi capability probe.\n---\n\n# Capability probe\n",
			name,
		)
		if err := os.WriteFile(location, []byte(content), 0o600); err != nil {
			return skillFeatureProbe{}, cleanupSkillFeatureProbe(probe, err)
		}
		probe.skills = append(probe.skills, providers.Skill{Name: name, Location: location})
	}
	return probe, nil
}

func cleanupSkillFeatureProbe(probe skillFeatureProbe, cause error) error {
	if probe.cleanup == nil {
		return cause
	}
	if err := probe.cleanup(); err != nil {
		return errors.Join(cause, fmt.Errorf("remove Pi skill feature probe: %w", err))
	}
	return cause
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

func inspectRPCCommands(
	ctx context.Context,
	spec providers.CommandSpec,
) ([]Command, []providers.SkillDiagnostic, error) {
	cmd := exec.CommandContext(ctx, spec.Path, spec.Args...)
	cmd.Dir = spec.Workdir
	if len(spec.Env) > 0 {
		cmd.Env = append(os.Environ(), spec.Env...)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, fmt.Errorf("open Pi RPC stdin: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, fmt.Errorf("open Pi RPC stdout: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, nil, fmt.Errorf("open Pi RPC stderr: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}

	runtime := NewRuntime(stdin, RuntimeCallbacks{})
	stdoutDone := make(chan struct{})
	go func() {
		runtime.Read(stdout)
		close(stdoutDone)
	}()
	stderrResult := make(chan string, 1)
	go func() {
		data, _ := io.ReadAll(io.LimitReader(stderr, 1024*1024))
		stderrResult <- strings.TrimSpace(string(data))
	}()
	processDone := make(chan struct{})
	var processErr error
	go func() {
		processErr = cmd.Wait()
		close(processDone)
	}()

	requestCtx, cancelRequest := context.WithCancel(ctx)
	result := make(chan struct {
		commands []Command
		err      error
	}, 1)
	go func() {
		commands, requestErr := runtime.GetCommands(requestCtx)
		result <- struct {
			commands []Command
			err      error
		}{commands: commands, err: requestErr}
	}()

	var commands []Command
	var inspectErr error
	select {
	case got := <-result:
		commands, inspectErr = got.commands, got.err
	case <-processDone:
		inspectErr = fmt.Errorf("Pi RPC exited before get_commands response: %w", processErr)
	case <-ctx.Done():
		inspectErr = ctx.Err()
	}
	cancelRequest()
	_ = stdin.Close()
	select {
	case <-processDone:
	default:
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		<-processDone
	}
	<-stdoutDone
	stderrText := <-stderrResult
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, nil, ctxErr
	}
	if inspectErr != nil {
		if unsupportedSkillFlagOutput(spec.Args, stderrText) {
			return nil, nil, fmt.Errorf("%w: %v (stderr: %s)", errSkillFlagsUnsupported, inspectErr, stderrText)
		}
		if stderrText != "" {
			return nil, nil, fmt.Errorf("%w (stderr: %s)", inspectErr, stderrText)
		}
		return nil, nil, inspectErr
	}
	var diagnostics []providers.SkillDiagnostic
	if stderrText != "" {
		diagnostics = append(diagnostics, providers.SkillDiagnostic{Message: stderrText})
	}
	return commands, diagnostics, nil
}

func unsupportedSkillFlagOutput(args []string, stderr string) bool {
	stderr = strings.ToLower(stderr)
	mentionsSkillFlag := false
	for _, arg := range args {
		if arg == "--no-skills" || arg == "--skill" {
			if strings.Contains(stderr, arg) {
				mentionsSkillFlag = true
				break
			}
		}
	}
	if !mentionsSkillFlag {
		return false
	}
	return strings.Contains(stderr, "unknown option") ||
		strings.Contains(stderr, "unknown argument") ||
		strings.Contains(stderr, "unrecognized option") ||
		strings.Contains(stderr, "unrecognized argument") ||
		strings.Contains(stderr, "unexpected argument")
}

func catalogSkills(commands []Command) ([]providers.Skill, error) {
	var skills []providers.Skill
	for index, command := range commands {
		if command.Source != "skill" {
			continue
		}
		if !strings.HasPrefix(command.Name, "skill:") || command.Name == "skill:" {
			return nil, fmt.Errorf("structured command %d has skill source without a skill: name", index)
		}
		if strings.TrimSpace(command.Path) == "" {
			return nil, fmt.Errorf("structured command %d has skill source without a path", index)
		}
		skills = append(skills, providers.Skill{
			Name:        strings.TrimPrefix(command.Name, "skill:"),
			Description: command.Description,
			Location:    command.Path,
			Origin:      piSkillOrigin(command.Location),
			Enabled:     "enabled",
		})
	}
	sort.SliceStable(skills, func(left, right int) bool {
		if skills[left].Name == skills[right].Name {
			return skills[left].Location < skills[right].Location
		}
		return skills[left].Name < skills[right].Name
	})
	return skills, nil
}

func piSkillOrigin(location string) string {
	switch location {
	case "user":
		return "user"
	case "project":
		return "project"
	case "path":
		return "additional"
	default:
		return ""
	}
}

// ApplySkillPolicy converts an exact Pi policy into --no-skills and repeated
// --skill flags. The returned registry must be checked on the actual process
// before its first prompt.
func ApplySkillPolicy(
	spec providers.CommandSpec,
	policy providers.SkillPolicy,
	catalog []providers.Skill,
) (providers.CommandSpec, []providers.Skill, error) {
	if policy.Mode == "" {
		for _, root := range policy.ExtraRoots {
			spec.Args = append(spec.Args, "--skill", root)
		}
		return spec, nil, nil
	}
	if len(policy.ExtraRoots) > 0 {
		return providers.CommandSpec{}, nil, fmt.Errorf("%w: Pi exact selection cannot combine extra roots with %s", providers.ErrSkillPolicyUnsupported, policy.Mode)
	}

	expected := make([]providers.Skill, 0, len(catalog))
	switch policy.Mode {
	case "none":
		// Preserve a non-nil empty slice so callers can distinguish an exact
		// empty registry from a policy that needs no registry verification.
		expected = []providers.Skill{}
	case "only":
		resolved, err := resolvePolicySkills(policy.Skills, catalog)
		if err != nil {
			return providers.CommandSpec{}, nil, err
		}
		expected = resolved
	case "except":
		excluded, err := resolvePolicySkills(policy.Skills, catalog)
		if err != nil {
			return providers.CommandSpec{}, nil, err
		}
		excludedSet := make(map[string]struct{}, len(excluded))
		for _, skill := range excluded {
			excludedSet[skillIdentity(skill)] = struct{}{}
		}
		for _, skill := range catalog {
			if _, excluded := excludedSet[skillIdentity(skill)]; !excluded {
				expected = append(expected, skill)
			}
		}
	default:
		return providers.CommandSpec{}, nil, fmt.Errorf("%w: unsupported Pi skill mode %q", providers.ErrSkillPolicyUnsupported, policy.Mode)
	}

	for _, skill := range expected {
		if strings.TrimSpace(skill.Location) == "" {
			return providers.CommandSpec{}, nil, fmt.Errorf("%w: Pi skill %q has no authoritative location", providers.ErrSkillPolicyUnsupported, skill.Name)
		}
	}
	spec.Args = append(spec.Args, "--no-skills")
	for _, skill := range expected {
		spec.Args = append(spec.Args, "--skill", skill.Location)
	}
	return spec, expected, nil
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
			return nil, fmt.Errorf("%w: Pi skill reference %d is %s", providers.ErrSkillPolicyUnsupported, index, reason)
		}
		identity := skillIdentity(matches[0])
		if _, exists := seen[identity]; exists {
			continue
		}
		seen[identity] = struct{}{}
		resolved = append(resolved, matches[0])
	}
	return resolved, nil
}

func skillIdentity(skill providers.Skill) string {
	return skill.Name + "\x00" + skill.Location
}

// VerifySkillRegistry compares the actual process's structured registry with
// the exact policy plan, catching missing and extension-injected skills.
func VerifySkillRegistry(commands []Command, expected []providers.Skill) error {
	actual, err := catalogSkills(commands)
	if err != nil {
		return fmt.Errorf("%w: verify Pi registry: %v", providers.ErrSkillPolicyUnsupported, err)
	}
	expectedCounts := make(map[string]int, len(expected))
	for _, skill := range expected {
		expectedCounts[skillIdentity(skill)]++
	}
	actualCounts := make(map[string]int, len(actual))
	for _, skill := range actual {
		identity := skillIdentity(skill)
		actualCounts[identity]++
		if actualCounts[identity] > expectedCounts[identity] {
			return fmt.Errorf("%w: Pi registry contains unexpected skill %q at %q", providers.ErrSkillPolicyUnsupported, skill.Name, skill.Location)
		}
	}
	for _, skill := range expected {
		identity := skillIdentity(skill)
		if actualCounts[identity] < expectedCounts[identity] {
			return fmt.Errorf("%w: Pi registry is missing skill %q at %q", providers.ErrSkillPolicyUnsupported, skill.Name, skill.Location)
		}
	}
	return nil
}

var _ providers.SkillInspector = providers.SkillInspectorFunc(InspectSkills)
