package providers

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode"
)

// InspectExecutable resolves command consistently with provider startup and
// performs a best-effort, read-only version probe.
func InspectExecutable(
	ctx context.Context,
	command string,
	workdir string,
	env []string,
) (SkillInspection, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return SkillInspection{}, err
	}
	path, err := ResolveExecutable(command, workdir)
	if err != nil {
		return SkillInspection{}, fmt.Errorf("resolve executable %q: %w", command, err)
	}
	inspection := SkillInspection{Command: command, Path: path}

	cmd := exec.CommandContext(ctx, path, "--version")
	cmd.Dir = workdir
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	output, versionErr := cmd.CombinedOutput()
	if err := ctx.Err(); err != nil {
		return SkillInspection{}, err
	}
	if versionErr != nil {
		inspection.Diagnostics = append(inspection.Diagnostics, SkillDiagnostic{
			Message: fmt.Sprintf("inspect version: %v", versionErr),
		})
		return inspection, nil
	}
	if version, ok := ParseVersion(string(output)); ok {
		inspection.Version = version
		return inspection, nil
	}
	inspection.Diagnostics = append(inspection.Diagnostics, SkillDiagnostic{
		Message: fmt.Sprintf("inspect version: unrecognized output %q", strings.TrimSpace(string(output))),
	})
	return inspection, nil
}

// ResolveExecutable resolves slash-containing relative commands against the
// provider workdir and ordinary command names through the ambient PATH.
func ResolveExecutable(command, workdir string) (string, error) {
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

// ParseVersion extracts a conventional dotted version token from CLI output.
func ParseVersion(raw string) (string, bool) {
	for _, field := range strings.Fields(raw) {
		version := strings.Trim(field, "()[]{}:;,\"")
		version = strings.TrimPrefix(version, "v")
		if version == "" || !unicode.IsDigit(rune(version[0])) || !strings.Contains(version, ".") {
			continue
		}
		valid := true
		for _, char := range version {
			if unicode.IsLetter(char) || unicode.IsDigit(char) || strings.ContainsRune(".-+", char) {
				continue
			}
			valid = false
			break
		}
		if valid {
			return version, true
		}
	}
	return "", false
}
