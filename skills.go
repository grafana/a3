package a3

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	providerinternal "github.com/grafana/a3/internal/providers"
	providerclaude "github.com/grafana/a3/internal/providers/claude"
	providercodex "github.com/grafana/a3/internal/providers/codex"
	providercursor "github.com/grafana/a3/internal/providers/cursor"
	providergemini "github.com/grafana/a3/internal/providers/gemini"
	provideropencode "github.com/grafana/a3/internal/providers/opencode"
	providerpi "github.com/grafana/a3/internal/providers/pi"
	providerqwen "github.com/grafana/a3/internal/providers/qwen"
)

// SkillMode selects how a conversation's native skill registry is constrained.
// The zero value preserves the provider's default skill behavior.
type SkillMode string

const (
	// SkillModeDefault preserves the provider's default skill selection. It may
	// still add process-local roots through SkillPolicy.ExtraRoots, but requires
	// SkillPolicy.Skills to be empty.
	SkillModeDefault SkillMode = ""
	// SkillModeNone requests an empty native skill registry and requires both
	// SkillPolicy.Skills and SkillPolicy.ExtraRoots to be empty.
	SkillModeNone SkillMode = "none"
	// SkillModeOnly requests that only the non-empty SkillPolicy.Skills set is
	// available through the provider's native skill registry.
	SkillModeOnly SkillMode = "only"
	// SkillModeExcept requests that every native skill except the non-empty
	// SkillPolicy.Skills set remains available.
	SkillModeExcept SkillMode = "except"
)

// SkillRef identifies a native skill by provider-visible name, location, or
// both. A provider resolves a name to a location only through an authoritative
// structured catalog.
type SkillRef struct {
	// Name is the provider-visible skill name.
	Name string
	// Location is the provider-visible skill location, typically SKILL.md.
	Location string
}

// SkillPolicy is a process-local skill policy for one conversation managed by
// Client.Start or Client.Ask and all of its child threads. Client.StartCommand
// ignores it because the caller supplies that command exactly. Exact
// enforcement constrains the provider's native skill registry but is not a
// filesystem security boundary: ordinary file, shell, or equivalent tools may
// still access skill files.
//
// The zero value preserves the provider's current behavior. Nonzero operations
// require exact native-registry enforcement by default; AllowModelOnly opts in
// to weaker enforcement when that is all an installed provider supports. a3
// rejects unsupported guarantees before submitting the initial prompt and
// never persists this policy to user, project, or provider configuration.
type SkillPolicy struct {
	// Mode selects the requested skill-set operation.
	Mode SkillMode
	// Skills identifies the selected or excluded skills for Only or Except.
	Skills []SkillRef
	// ExtraRoots adds process-local native skill roots where supported.
	ExtraRoots []string
	// AllowModelOnly permits enforcement which hides or denies skills to the
	// model but cannot prevent direct user invocation or ordinary file access.
	AllowModelOnly bool
}

// SkillInspectionRequest selects one installed provider executable to inspect.
// Inspection is fresh on every call, uses only authoritative structured native
// sources, and does not mutate persistent provider configuration.
type SkillInspectionRequest struct {
	// Provider selects the provider integration to inspect.
	Provider Provider
	// Workdir scopes provider-native discovery. Empty uses the current working
	// directory, consistently with Start.
	Workdir string
	// CommandPath overrides the provider executable path.
	CommandPath string
	// Env contains KEY=value process environment overrides applied to probe
	// subprocesses. Executable selection and lookup still use CommandPath, the
	// ambient A3_*_BIN setting, and the ambient PATH. The slice is not retained.
	Env []string
}

// SkillInspection describes native skill functionality for one installed
// provider integration. Catalog and activity data come from structured native
// probes; policy support can also reflect provider-specific process controls
// that Client.Start validates before use. Unsupported catalog functionality is
// a successful inspection result. Skills are sorted by Name then Location,
// preserving duplicate names at different locations. No entry contains full
// skill instructions or native identifiers.
type SkillInspection struct {
	// Provider is the inspected provider.
	Provider Provider
	// Command is the provider command selected by CommandPath, an A3_*_BIN
	// environment override, or the provider's default executable name.
	Command string
	// Path is the executable path resolved for Command.
	Path string
	// Version is best effort and may be empty when probing otherwise succeeds.
	Version string
	// Support reports the installed integration's available functionality.
	Support SkillSupport
	// Skills is the effective structured catalog, or empty when unavailable.
	Skills []Skill
	// Diagnostics preserves non-fatal inspection diagnostics, including native
	// warnings and a3-generated version or feature-probe status.
	Diagnostics []SkillDiagnostic
}

// SkillSupport reports guarantees available from the inspected provider
// integration. Values combine installed structured protocol results with
// provider-specific process controls; Client.Start still validates the exact
// requested mode and option combination before submitting a prompt.
type SkillSupport struct {
	// Catalog reports whether the structured catalog is unavailable, partial,
	// or complete for the effective provider registry.
	Catalog SkillCatalogSupport
	// DisableAll reports enforcement available for SkillModeNone.
	DisableAll SkillEnforcement
	// SelectOnly reports enforcement available for SkillModeOnly.
	SelectOnly SkillEnforcement
	// DisableSome reports enforcement available for SkillModeExcept.
	DisableSome SkillEnforcement
	// ExtraRoots reports whether process-local additional roots are available in
	// at least one supported policy combination. Support may depend on Mode, and
	// Client.Start validates the requested combination.
	ExtraRoots bool
	// Activity reports whether native skill activations can be identified
	// unambiguously in ActivityEvent.
	Activity SkillActivitySupport
}

// SkillCatalogSupport describes the completeness of an authoritative native
// skill catalog.
type SkillCatalogSupport string

const (
	// SkillCatalogUnsupported means no authoritative structured catalog is
	// available. Inspection still succeeds with an empty Skills slice.
	SkillCatalogUnsupported SkillCatalogSupport = "unsupported"
	// SkillCatalogPartial means the structured source intentionally exposes only
	// part of the effective native skill registry.
	SkillCatalogPartial SkillCatalogSupport = "partial"
	// SkillCatalogComplete means the structured source describes the effective
	// native skill registry for the inspected workdir.
	SkillCatalogComplete SkillCatalogSupport = "complete"
)

// SkillEnforcement describes how strongly a provider can apply one skill-set
// operation for its process and descendants.
type SkillEnforcement string

const (
	// SkillEnforcementUnsupported means the requested registry operation cannot
	// be guaranteed by the installed provider version.
	SkillEnforcementUnsupported SkillEnforcement = "unsupported"
	// SkillEnforcementModelOnly means the provider can hide or deny skills to the
	// model but direct user invocation or ordinary file access can bypass it.
	SkillEnforcementModelOnly SkillEnforcement = "model-only"
	// SkillEnforcementExact means excluded skills are unavailable through the
	// native registry for the provider process and descendants. It is not a
	// filesystem security boundary.
	SkillEnforcementExact SkillEnforcement = "exact"
)

// SkillActivitySupport describes whether a provider emits unambiguous native
// skill activation evidence.
type SkillActivitySupport string

const (
	// SkillActivityUnsupported means no unambiguous native skill activation
	// evidence is available.
	SkillActivityUnsupported SkillActivitySupport = "unsupported"
	// SkillActivityNative means explicit native evidence is reported as an
	// ActivityKindSkill event, including its ThreadID when provided.
	SkillActivityNative SkillActivitySupport = "native"
)

// SkillState describes a provider-reported boolean skill property. Unknown is
// used when the structured native source does not report that property.
type SkillState string

const (
	// SkillStateUnknown means the structured native source omitted the property.
	SkillStateUnknown SkillState = ""
	// SkillStateEnabled means the native source explicitly reported true.
	SkillStateEnabled SkillState = "enabled"
	// SkillStateDisabled means the native source explicitly reported false.
	SkillStateDisabled SkillState = "disabled"
)

// SkillOrigin describes where a provider reports that a skill came from.
type SkillOrigin string

const (
	// SkillOriginUnknown means the structured native source omitted or did not
	// expose a recognizable origin.
	SkillOriginUnknown SkillOrigin = ""
	// SkillOriginBuiltin identifies a provider-bundled skill.
	SkillOriginBuiltin SkillOrigin = "builtin"
	// SkillOriginUser identifies a user-scoped skill.
	SkillOriginUser SkillOrigin = "user"
	// SkillOriginProject identifies a workdir- or project-scoped skill.
	SkillOriginProject SkillOrigin = "project"
	// SkillOriginAdditional identifies a skill from a process-local extra root.
	SkillOriginAdditional SkillOrigin = "additional"
	// SkillOriginPlugin identifies a skill supplied by a provider plugin.
	SkillOriginPlugin SkillOrigin = "plugin"
)

// Skill is one entry from an authoritative structured native catalog. It omits
// full skill instructions and provider-native identifiers by design. Duplicate
// names are preserved when their locations differ.
type Skill struct {
	// Name is the provider-visible skill name.
	Name string
	// Description is catalog metadata, not the skill instructions.
	Description string
	// Location is the provider-visible skill location when reported.
	Location string
	// Origin is the provider-reported source category when known.
	Origin SkillOrigin
	// Enabled reports the provider's effective enablement state when known.
	Enabled SkillState
	// ModelInvocable reports whether the provider exposes the skill to the model
	// when the structured source distinguishes that state.
	ModelInvocable SkillState
}

// SkillDiagnostic is one non-fatal inspection diagnostic, including native
// provider warnings and a3-generated probe status.
type SkillDiagnostic struct {
	// Location identifies the native file or catalog entry when one was supplied.
	Location string
	// Message is a non-fatal human-readable diagnostic.
	Message string
}

// ErrSkillPolicyUnsupported reports that an installed provider cannot supply
// a requested skill-policy guarantee. Returned errors wrap this sentinel with
// the provider, mode, and reason.
var ErrSkillPolicyUnsupported = errors.New("skill policy unsupported")

// InspectSkills performs a fresh structured inspection of the selected
// provider executable. Catalog support that is unavailable is reported as a
// successful inspection with SkillCatalogUnsupported; process, context, and
// malformed-protocol failures are returned as errors.
func InspectSkills(
	ctx context.Context,
	req SkillInspectionRequest,
) (SkillInspection, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return SkillInspection{}, err
	}
	if req.Provider == "" {
		return SkillInspection{}, fmt.Errorf("%w: empty", ErrUnknownProvider)
	}
	var inspector providerinternal.SkillInspector
	switch req.Provider {
	case Claude:
		inspector = providerinternal.SkillInspectorFunc(providerclaude.InspectSkills)
	case Codex:
		inspector = providerinternal.SkillInspectorFunc(providercodex.InspectSkills)
	case Gemini:
		inspector = providerinternal.SkillInspectorFunc(providergemini.InspectSkills)
	case Cursor:
		inspector = providerinternal.SkillInspectorFunc(providercursor.InspectSkills)
	case Qwen:
		inspector = providerinternal.SkillInspectorFunc(providerqwen.InspectSkills)
	case Opencode:
		inspector = providerinternal.SkillInspectorFunc(provideropencode.InspectSkills)
	case Pi:
		inspector = providerinternal.SkillInspectorFunc(providerpi.InspectSkills)
	default:
		return SkillInspection{}, fmt.Errorf("%w: %s", ErrUnknownProvider, req.Provider)
	}
	workdir := req.Workdir
	if workdir == "" {
		var err error
		workdir, err = os.Getwd()
		if err != nil {
			return SkillInspection{}, fmt.Errorf("get current workdir: %w", err)
		}
	}
	internal, err := inspector.InspectSkills(ctx, providerinternal.SkillInspectionRequest{
		CommandPath: req.CommandPath,
		Workdir:     workdir,
		Env:         append([]string(nil), req.Env...),
	})
	if err != nil {
		return SkillInspection{}, fmt.Errorf("inspect %s skills: %w", req.Provider, err)
	}
	return publicSkillInspection(req.Provider, internal), nil
}

func publicSkillInspection(
	provider Provider,
	internal providerinternal.SkillInspection,
) SkillInspection {
	inspection := SkillInspection{
		Provider: provider,
		Command:  internal.Command,
		Path:     internal.Path,
		Version:  internal.Version,
		Support: SkillSupport{
			Catalog:     SkillCatalogSupport(internal.Support.Catalog),
			DisableAll:  SkillEnforcement(internal.Support.DisableAll),
			SelectOnly:  SkillEnforcement(internal.Support.SelectOnly),
			DisableSome: SkillEnforcement(internal.Support.DisableSome),
			ExtraRoots:  internal.Support.ExtraRoots,
			Activity:    SkillActivitySupport(internal.Support.Activity),
		},
	}
	for _, skill := range internal.Skills {
		inspection.Skills = append(inspection.Skills, Skill{
			Name:           skill.Name,
			Description:    skill.Description,
			Location:       skill.Location,
			Origin:         SkillOrigin(skill.Origin),
			Enabled:        SkillState(skill.Enabled),
			ModelInvocable: SkillState(skill.ModelInvocable),
		})
	}
	for _, diagnostic := range internal.Diagnostics {
		inspection.Diagnostics = append(inspection.Diagnostics, SkillDiagnostic{
			Location: diagnostic.Location,
			Message:  diagnostic.Message,
		})
	}
	return inspection
}

func (c *Client) checkSkillPolicySupport(
	ctx context.Context,
	req Request,
	workdir string,
) (*SkillInspection, error) {
	policy := req.Skills
	if policy.Mode == SkillModeDefault && len(policy.ExtraRoots) == 0 {
		return nil, nil
	}
	inspection, err := c.skillInspector(ctx, SkillInspectionRequest{
		Provider:    req.Provider,
		Workdir:     workdir,
		CommandPath: req.CommandPath,
		Env:         append([]string(nil), req.Env...),
	})
	if err != nil {
		return nil, fmt.Errorf("inspect %s skill policy support: %w", req.Provider, err)
	}
	if len(policy.ExtraRoots) > 0 && !inspection.Support.ExtraRoots {
		return nil, unsupportedSkillPolicyError(req.Provider, policy.Mode, "process-local extra roots are unavailable")
	}

	var enforcement SkillEnforcement
	switch policy.Mode {
	case SkillModeNone:
		enforcement = inspection.Support.DisableAll
	case SkillModeOnly:
		enforcement = inspection.Support.SelectOnly
	case SkillModeExcept:
		enforcement = inspection.Support.DisableSome
	default:
		return &inspection, nil
	}
	if enforcement == SkillEnforcementExact {
		return &inspection, nil
	}
	if enforcement == SkillEnforcementModelOnly && policy.AllowModelOnly {
		return &inspection, nil
	}
	reason := fmt.Sprintf("installed provider offers %s enforcement", enforcement)
	if enforcement == SkillEnforcementModelOnly {
		reason += "; set AllowModelOnly to opt in"
	}
	return nil, unsupportedSkillPolicyError(req.Provider, policy.Mode, reason)
}

func applyInspectedSkillPolicy(
	req Request,
	spec CommandSpec,
	inspection *SkillInspection,
) (Request, CommandSpec, func(), error) {
	if inspection == nil {
		return req, spec, nil, nil
	}
	path := spec.Path
	if inspection.Path != "" {
		path = inspection.Path
	}
	internalSpec := providerinternal.CommandSpec{
		Path: path, Args: append([]string(nil), spec.Args...),
		Env: append([]string(nil), spec.Env...), Workdir: spec.Workdir,
	}
	policy := internalProviderRequest(req).Skills
	catalog := make([]providerinternal.Skill, 0, len(inspection.Skills))
	for _, skill := range inspection.Skills {
		catalog = append(catalog, providerinternal.Skill{
			Name: skill.Name, Description: skill.Description, Location: skill.Location,
			Origin: string(skill.Origin), Enabled: string(skill.Enabled), ModelInvocable: string(skill.ModelInvocable),
		})
	}

	var err error
	var cleanup func()
	switch req.Provider {
	case Pi:
		var expected []providerinternal.Skill
		internalSpec, expected, err = providerpi.ApplySkillPolicy(internalSpec, policy, catalog)
		if err == nil && req.Skills.Mode != SkillModeDefault {
			req.verifySkillRegistry = true
			for _, skill := range expected {
				req.skillExpected = append(req.skillExpected, SkillRef{Name: skill.Name, Location: skill.Location})
			}
		}
	case Opencode:
		internalSpec, err = provideropencode.ApplySkillPolicy(internalSpec, policy, catalog)
	case Gemini:
		internalSpec, cleanup, err = providergemini.ApplySkillPolicy(internalSpec, policy)
	}
	if err != nil {
		if cleanup != nil {
			cleanup()
		}
		if errors.Is(err, providerinternal.ErrSkillPolicyUnsupported) {
			return Request{}, CommandSpec{}, nil, unsupportedSkillPolicyError(req.Provider, req.Skills.Mode, err.Error())
		}
		return Request{}, CommandSpec{}, nil, err
	}
	return req, CommandSpec{
		Path: internalSpec.Path, Args: internalSpec.Args,
		Env: internalSpec.Env, Workdir: internalSpec.Workdir,
	}, cleanup, nil
}

func unsupportedSkillPolicyError(provider Provider, mode SkillMode, reason string) error {
	modeLabel := string(mode)
	if modeLabel == "" {
		modeLabel = "default"
	}
	return fmt.Errorf("%s skill policy mode %s: %w: %s", provider, modeLabel, ErrSkillPolicyUnsupported, reason)
}

func validateSkillPolicy(policy SkillPolicy) error {
	switch policy.Mode {
	case SkillModeDefault:
		if len(policy.Skills) != 0 {
			return errors.New("default skill policy cannot select or exclude skills")
		}
	case SkillModeNone:
		if len(policy.Skills) != 0 {
			return errors.New("none skill policy requires an empty skill list")
		}
		if len(policy.ExtraRoots) != 0 {
			return errors.New("none skill policy cannot add extra roots")
		}
	case SkillModeOnly, SkillModeExcept:
		if len(policy.Skills) == 0 {
			return fmt.Errorf("%s skill policy requires at least one skill", policy.Mode)
		}
	default:
		return fmt.Errorf("unsupported skill policy mode %q", policy.Mode)
	}

	for i, skill := range policy.Skills {
		if strings.TrimSpace(skill.Name) == "" && strings.TrimSpace(skill.Location) == "" {
			return fmt.Errorf("skill %d requires a name, location, or both", i)
		}
	}
	for i, root := range policy.ExtraRoots {
		if strings.TrimSpace(root) == "" {
			return fmt.Errorf("skill root %d requires a non-blank path", i)
		}
	}
	return nil
}
