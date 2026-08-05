package codex

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/grafana/a3/internal/providers"
	appserver "github.com/grafana/a3/internal/providers/codex/internal/appserver"
	"github.com/grafana/a3/pkg/proc"
)

type skillInspectionDependencies struct {
	resolve func(string, string) (string, error)
	inspect func(context.Context, providers.CommandSpec) (appserver.SkillInspection, error)
	version func(context.Context, string, providers.CommandSpec) (string, error)
}

// InspectSkills performs a fresh structured Codex app-server feature probe.
func InspectSkills(
	ctx context.Context,
	req providers.SkillInspectionRequest,
) (providers.SkillInspection, error) {
	return inspectSkills(ctx, req, skillInspectionDependencies{
		resolve: resolveExecutable,
		inspect: inspectAppServerSkills,
		version: inspectCodexVersion,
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
	spec, err := Build(providers.Request{
		CommandPath: req.CommandPath,
		Workdir:     req.Workdir,
		Env:         append([]string(nil), req.Env...),
	})
	if err != nil {
		return providers.SkillInspection{}, fmt.Errorf("build Codex skill inspector: %w", err)
	}
	command := spec.Path
	path, err := deps.resolve(command, spec.Workdir)
	if err != nil {
		return providers.SkillInspection{}, fmt.Errorf("resolve Codex executable %q: %w", command, err)
	}
	spec.Path = path
	native, err := deps.inspect(ctx, spec)
	if err != nil {
		return providers.SkillInspection{}, fmt.Errorf("inspect Codex skills: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return providers.SkillInspection{}, err
	}

	inspection := providers.SkillInspection{
		Command: command,
		Path:    path,
		Support: providers.SkillSupport{
			Catalog:     providers.SkillCatalogUnsupported,
			DisableAll:  providers.SkillEnforcementUnsupported,
			SelectOnly:  providers.SkillEnforcementUnsupported,
			DisableSome: providers.SkillEnforcementUnsupported,
			ExtraRoots:  native.ExtraRoots,
			Activity:    providers.SkillActivityUnsupported,
		},
	}
	if native.Supported {
		inspection.Support.Catalog = providers.SkillCatalogComplete
		inspection.Support.Activity = providers.SkillActivityNative
		if native.Partial {
			inspection.Support.Catalog = providers.SkillCatalogPartial
		}
	}
	for _, skill := range native.Skills {
		inspection.Skills = append(inspection.Skills, providers.Skill{
			Name:        skill.Name,
			Description: skill.Description,
			Location:    skill.Location,
			Origin:      skill.Origin,
			Enabled:     skill.Enabled,
		})
	}
	for _, diagnostic := range native.Diagnostics {
		inspection.Diagnostics = append(inspection.Diagnostics, providers.SkillDiagnostic{
			Location: diagnostic.Location,
			Message:  diagnostic.Message,
		})
	}

	rawVersion, versionErr := deps.version(ctx, path, spec)
	if err := ctx.Err(); err != nil {
		return providers.SkillInspection{}, err
	}
	if versionErr != nil {
		inspection.Diagnostics = append(inspection.Diagnostics, providers.SkillDiagnostic{
			Message: fmt.Sprintf("inspect Codex version: %v", versionErr),
		})
	} else if version, ok := parseCodexVersion(rawVersion); ok {
		inspection.Version = version
	} else {
		inspection.Diagnostics = append(inspection.Diagnostics, providers.SkillDiagnostic{
			Message: fmt.Sprintf("inspect Codex version: unrecognized output %q", strings.TrimSpace(rawVersion)),
		})
	}
	return inspection, nil
}

func resolveExecutable(command, workdir string) (string, error) {
	candidate := command
	if !filepath.IsAbs(candidate) && strings.ContainsRune(candidate, filepath.Separator) {
		base := workdir
		if base == "" {
			var err error
			base, err = os.Getwd()
			if err != nil {
				return "", err
			}
		}
		candidate = filepath.Join(base, candidate)
	}
	path, err := exec.LookPath(candidate)
	if err != nil {
		return "", err
	}
	return filepath.Abs(path)
}

func inspectCodexVersion(
	ctx context.Context,
	path string,
	spec providers.CommandSpec,
) (string, error) {
	cmd := exec.CommandContext(ctx, path, "--version")
	cmd.Dir = spec.Workdir
	if len(spec.Env) > 0 {
		cmd.Env = append(os.Environ(), spec.Env...)
	}
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("run %s --version: %w", path, err)
	}
	return string(output), nil
}

func parseCodexVersion(raw string) (string, bool) {
	fields := strings.Fields(raw)
	if len(fields) < 2 || !strings.Contains(strings.ToLower(fields[0]), "codex") {
		return "", false
	}
	version := strings.TrimPrefix(fields[len(fields)-1], "v")
	if version == "" || !unicode.IsDigit(rune(version[0])) || !strings.Contains(version, ".") {
		return "", false
	}
	for _, char := range version {
		if !unicode.IsLetter(char) && !unicode.IsDigit(char) && !strings.ContainsRune(".-+", char) {
			return "", false
		}
	}
	return version, true
}

func inspectAppServerSkills(
	ctx context.Context,
	spec providers.CommandSpec,
) (appserver.SkillInspection, error) {
	process, err := proc.Start(ctx, proc.Command{
		Path: spec.Path, Args: spec.Args, Env: spec.Env, Workdir: spec.Workdir,
	})
	if err != nil {
		return appserver.SkillInspection{}, err
	}
	return inspectStartedAppServer(ctx, process, spec.Workdir)
}

func inspectStartedAppServer(
	ctx context.Context,
	process proc.Process,
	workdir string,
) (appserver.SkillInspection, error) {
	result := make(chan appserver.SkillInspection, 1)
	protocolErr := make(chan error, 1)
	inspector := appserver.NewSkillInspector(process.Stdin(), workdir, appserver.SkillInspectorCallbacks{
		Complete: func(inspection appserver.SkillInspection) { result <- inspection },
		Error:    func(err error) { protocolErr <- err },
	})

	stdoutDone := make(chan error, 1)
	go func() {
		scanner := bufio.NewScanner(process.Stdout())
		scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
		for scanner.Scan() {
			inspector.HandleLine(scanner.Text())
		}
		stdoutDone <- scanner.Err()
	}()
	stderrDone := make(chan string, 1)
	go func() {
		data, _ := io.ReadAll(io.LimitReader(process.Stderr(), 1024*1024))
		stderrDone <- strings.TrimSpace(string(data))
	}()

	if err := inspector.Start(); err != nil {
		shutdownInspectedProcess(process)
		<-stdoutDone
		<-stderrDone
		if ctxErr := ctx.Err(); ctxErr != nil {
			return appserver.SkillInspection{}, ctxErr
		}
		return appserver.SkillInspection{}, err
	}

	var inspection appserver.SkillInspection
	var inspectErr error
	stdoutConsumed := false
	select {
	case inspection = <-result:
	case inspectErr = <-protocolErr:
	case scanErr := <-stdoutDone:
		stdoutConsumed = true
		if ctxErr := ctx.Err(); ctxErr != nil {
			inspectErr = ctxErr
		} else if scanErr != nil {
			inspectErr = fmt.Errorf("read Codex app-server stdout: %w", scanErr)
		} else {
			inspectErr = io.ErrUnexpectedEOF
		}
	case <-ctx.Done():
		inspectErr = ctx.Err()
	}

	shutdownInspectedProcess(process)
	if !stdoutConsumed {
		<-stdoutDone
	}
	stderr := <-stderrDone
	if ctxErr := ctx.Err(); ctxErr != nil {
		inspectErr = ctxErr
	}
	if inspectErr != nil {
		if stderr != "" {
			return appserver.SkillInspection{}, fmt.Errorf("%w (stderr: %s)", inspectErr, stderr)
		}
		return appserver.SkillInspection{}, inspectErr
	}
	return inspection, nil
}

func shutdownInspectedProcess(process proc.Process) {
	_ = process.Stdin().Close()
	_ = process.Kill()
	_ = process.Wait()
}

var _ providers.SkillInspector = providers.SkillInspectorFunc(InspectSkills)
