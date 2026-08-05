package providers

import (
	"context"
	"errors"
)

// ErrSkillPolicyUnsupported is the internal provider sentinel mapped to the
// public a3 sentinel at the root dispatch seam.
var ErrSkillPolicyUnsupported = errors.New("skill policy unsupported")

// SkillRef identifies a selected native skill without importing public API
// types into provider packages.
type SkillRef struct {
	Name     string
	Location string
}

// SkillPolicy is the validated internal form of one conversation policy.
type SkillPolicy struct {
	Mode           string
	Skills         []SkillRef
	ExtraRoots     []string
	AllowModelOnly bool
}

// IsZero reports whether policy preserves all provider defaults.
func (p SkillPolicy) IsZero() bool {
	return p.Mode == "" && len(p.Skills) == 0 && len(p.ExtraRoots) == 0 && !p.AllowModelOnly
}

// SkillInspectionRequest contains provider-neutral process settings for a
// structured native skill probe.
type SkillInspectionRequest struct {
	CommandPath string
	Workdir     string
	Env         []string
}

// SkillInspection is the provider-neutral internal result mapped by the root
// package to the public API.
type SkillInspection struct {
	Command     string
	Path        string
	Version     string
	Support     SkillSupport
	Skills      []Skill
	Diagnostics []SkillDiagnostic
}

// SkillSupport describes structured catalog, process policy, and activity
// guarantees available from an installed provider integration.
type SkillSupport struct {
	Catalog     SkillCatalogSupport
	DisableAll  SkillEnforcement
	SelectOnly  SkillEnforcement
	DisableSome SkillEnforcement
	ExtraRoots  bool
	Activity    SkillActivitySupport
}

type SkillCatalogSupport string

const (
	SkillCatalogUnsupported SkillCatalogSupport = "unsupported"
	SkillCatalogPartial     SkillCatalogSupport = "partial"
	SkillCatalogComplete    SkillCatalogSupport = "complete"
)

type SkillEnforcement string

const (
	SkillEnforcementUnsupported SkillEnforcement = "unsupported"
	SkillEnforcementModelOnly   SkillEnforcement = "model-only"
	SkillEnforcementExact       SkillEnforcement = "exact"
)

type SkillActivitySupport string

const (
	SkillActivityUnsupported SkillActivitySupport = "unsupported"
	SkillActivityNative      SkillActivitySupport = "native"
)

// Skill is one structured native catalog entry.
type Skill struct {
	Name           string
	Description    string
	Location       string
	Origin         string
	Enabled        string
	ModelInvocable string
}

// SkillDiagnostic is one non-fatal structured inspection warning.
type SkillDiagnostic struct {
	Location string
	Message  string
}

// SkillInspector is the small provider-facing inspection seam. Provider
// packages use only these DTOs and never import the public root package.
type SkillInspector interface {
	InspectSkills(context.Context, SkillInspectionRequest) (SkillInspection, error)
}

// SkillInspectorFunc adapts a function to SkillInspector.
type SkillInspectorFunc func(context.Context, SkillInspectionRequest) (SkillInspection, error)

// InspectSkills calls f with ctx and req.
func (f SkillInspectorFunc) InspectSkills(
	ctx context.Context,
	req SkillInspectionRequest,
) (SkillInspection, error) {
	return f(ctx, req)
}
