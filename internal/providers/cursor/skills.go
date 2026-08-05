package cursor

import (
	"context"
	"fmt"

	"github.com/grafana/a3/internal/providers"
)

// InspectSkills resolves the installed Cursor Agent CLI. Cursor's generic ACP
// command list has no stable skill discriminator, so all skill capabilities
// remain unsupported.
func InspectSkills(
	ctx context.Context,
	req providers.SkillInspectionRequest,
) (providers.SkillInspection, error) {
	command := commandPath(providers.Request{CommandPath: req.CommandPath}, "A3_CURSOR_BIN", "cursor-agent")
	inspection, err := providers.InspectExecutable(ctx, command, req.Workdir, req.Env)
	if err != nil {
		return providers.SkillInspection{}, fmt.Errorf("inspect Cursor executable: %w", err)
	}
	inspection.Support = providers.SkillSupport{
		Catalog:     providers.SkillCatalogUnsupported,
		DisableAll:  providers.SkillEnforcementUnsupported,
		SelectOnly:  providers.SkillEnforcementUnsupported,
		DisableSome: providers.SkillEnforcementUnsupported,
		Activity:    providers.SkillActivityUnsupported,
	}
	return inspection, nil
}

var _ providers.SkillInspector = providers.SkillInspectorFunc(InspectSkills)
