package gemini

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"

	"github.com/grafana/a3/internal/providers"
)

// InspectSkills resolves the installed Gemini CLI without parsing its
// human-oriented skills command. Explicit activate_skill activity remains
// available even though the pre-run catalog is unsupported.
func InspectSkills(
	ctx context.Context,
	req providers.SkillInspectionRequest,
) (providers.SkillInspection, error) {
	command := commandPath(providers.Request{CommandPath: req.CommandPath}, "A3_GEMINI_BIN", "gemini")
	inspection, err := providers.InspectExecutable(ctx, command, req.Workdir, req.Env)
	if err != nil {
		return providers.SkillInspection{}, fmt.Errorf("inspect Gemini executable: %w", err)
	}
	inspection.Support = providers.SkillSupport{
		Catalog:     providers.SkillCatalogUnsupported,
		DisableAll:  providers.SkillEnforcementUnsupported,
		SelectOnly:  providers.SkillEnforcementUnsupported,
		DisableSome: providers.SkillEnforcementUnsupported,
		Activity:    providers.SkillActivityNative,
	}
	if err := probePolicyFlag(ctx, inspection.Path, req.Workdir, req.Env); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return providers.SkillInspection{}, ctxErr
		}
		inspection.Diagnostics = append(inspection.Diagnostics, providers.SkillDiagnostic{
			Message: fmt.Sprintf("Gemini process-local --policy unavailable: %v", err),
		})
		return inspection, nil
	}
	inspection.Support.DisableAll = providers.SkillEnforcementModelOnly
	inspection.Support.SelectOnly = providers.SkillEnforcementModelOnly
	inspection.Support.DisableSome = providers.SkillEnforcementModelOnly
	return inspection, nil
}

func probePolicyFlag(ctx context.Context, path, workdir string, env []string) error {
	file, err := os.CreateTemp("", "a3-gemini-policy-probe-*.toml")
	if err != nil {
		return err
	}
	probePath := file.Name()
	defer func() { _ = os.Remove(probePath) }()
	if _, err := file.WriteString("# a3 process-local policy feature probe\n"); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, path, "--policy", probePath, "--version")
	cmd.Dir = workdir
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		return err
	}
	return nil
}

var _ providers.SkillInspector = providers.SkillInspectorFunc(InspectSkills)
