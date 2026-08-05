package claude

import (
	"context"
	"fmt"

	"github.com/grafana/a3/internal/providers"
)

// InspectSkills resolves the installed Claude CLI without starting an agent.
// Claude has no pre-run structured catalog, so only its explicit Skill tool
// activity is advertised.
func InspectSkills(
	ctx context.Context,
	req providers.SkillInspectionRequest,
) (providers.SkillInspection, error) {
	command := commandPath(providers.Request{CommandPath: req.CommandPath}, "A3_CLAUDE_BIN", "claude")
	inspection, err := providers.InspectExecutable(ctx, command, req.Workdir, req.Env)
	if err != nil {
		return providers.SkillInspection{}, fmt.Errorf("inspect Claude executable: %w", err)
	}
	inspection.Support = providers.SkillSupport{
		Catalog:     providers.SkillCatalogUnsupported,
		DisableAll:  providers.SkillEnforcementUnsupported,
		SelectOnly:  providers.SkillEnforcementUnsupported,
		DisableSome: providers.SkillEnforcementUnsupported,
		Activity:    providers.SkillActivityNative,
	}
	return inspection, nil
}

var _ providers.SkillInspector = providers.SkillInspectorFunc(InspectSkills)
