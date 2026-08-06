package a3_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/grafana/a3"
)

func TestSkillPublicAPI(t *testing.T) {
	t.Parallel()
	_ = a3.InspectSkills

	inspectionReq := a3.SkillInspectionRequest{
		Provider:    a3.Codex,
		Workdir:     "/workspace",
		CommandPath: "/usr/local/bin/codex",
		Env:         []string{"CODEX_HOME=/tmp/codex-home"},
	}
	if inspectionReq.Provider != a3.Codex || inspectionReq.Env[0] == "" {
		t.Fatalf("SkillInspectionRequest = %#v", inspectionReq)
	}

	policy := a3.SkillPolicy{
		Mode:           a3.SkillModeOnly,
		Skills:         []string{"review"},
		ExtraRoots:     []string{"/skills/extra"},
		AllowModelOnly: true,
	}
	req := a3.Request{Skills: policy}
	if req.Skills.Mode != a3.SkillModeOnly || req.Skills.Skills[0] != "review" {
		t.Fatalf("Request.Skills = %#v, want public skill policy", req.Skills)
	}
	var zeroMode a3.SkillMode
	if zeroMode != a3.SkillModeDefault {
		t.Fatalf("zero SkillMode = %v, want SkillModeDefault", zeroMode)
	}

	inspection := a3.SkillInspection{
		Provider: a3.Codex,
		Command:  "codex",
		Path:     "/usr/local/bin/codex",
		Version:  "1.2.3",
		Support: a3.SkillSupport{
			Catalog:     a3.SkillCatalogComplete,
			DisableAll:  a3.SkillEnforcementExact,
			SelectOnly:  a3.SkillEnforcementModelOnly,
			DisableSome: a3.SkillEnforcementUnsupported,
			ExtraRoots:  true,
			Activity:    a3.SkillActivityNative,
		},
		Skills: []a3.Skill{{
			Name:           "review",
			Origin:         a3.SkillOriginProject,
			Enabled:        a3.SkillStateEnabled,
			ModelInvocable: a3.SkillStateDisabled,
		}},
		Diagnostics: []a3.SkillDiagnostic{{
			Location: "/skills/review/SKILL.md",
			Message:  "warning",
		}},
	}
	if inspection.Support.Catalog != a3.SkillCatalogComplete || inspection.Path == "" {
		t.Fatalf("Catalog support = %q", inspection.Support.Catalog)
	}

	modeLabels := map[a3.SkillMode]string{
		a3.SkillModeDefault: "default",
		a3.SkillModeNone:    "none",
		a3.SkillModeOnly:    "only",
		a3.SkillModeExcept:  "except",
	}
	for mode, label := range modeLabels {
		if mode.String() != label {
			t.Fatalf("SkillMode(%d).String() = %q, want %q", int(mode), mode.String(), label)
		}
	}
	_ = []a3.SkillCatalogSupport{a3.SkillCatalogUnsupported, a3.SkillCatalogPartial, a3.SkillCatalogComplete}
	_ = []a3.SkillEnforcement{a3.SkillEnforcementUnsupported, a3.SkillEnforcementModelOnly, a3.SkillEnforcementExact}
	_ = []a3.SkillActivitySupport{a3.SkillActivityUnsupported, a3.SkillActivityNative}
	_ = []a3.SkillState{a3.SkillStateUnknown, a3.SkillStateEnabled, a3.SkillStateDisabled}
	_ = []a3.SkillOrigin{
		a3.SkillOriginUnknown,
		a3.SkillOriginBuiltin,
		a3.SkillOriginUser,
		a3.SkillOriginProject,
		a3.SkillOriginAdditional,
		a3.SkillOriginPlugin,
	}
	wrapped := fmt.Errorf("codex only policy: %w", a3.ErrSkillPolicyUnsupported)
	if !errors.Is(wrapped, a3.ErrSkillPolicyUnsupported) {
		t.Fatal("wrapped ErrSkillPolicyUnsupported does not match the sentinel")
	}
}
