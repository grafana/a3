package qwen

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/grafana/a3/internal/providers"
)

type skillInspectionDependencies struct {
	executable func(context.Context, string, string, []string) (providers.SkillInspection, error)
	serve      func(context.Context, providers.CommandSpec) (string, func(), error)
}

var errServeUnsupported = errors.New("Qwen structured Serve protocol is unsupported")

type workspaceSkillSnapshot struct {
	V            *int    `json:"v"`
	WorkspaceCWD *string `json:"workspaceCwd"`
	Initialized  *bool   `json:"initialized"`
	Skills       *[]struct {
		Kind           *string `json:"kind"`
		Status         *string `json:"status"`
		Name           *string `json:"name"`
		Description    *string `json:"description"`
		Level          *string `json:"level"`
		ModelInvocable *bool   `json:"modelInvocable"`
		InstalledPath  string  `json:"installedPath"`
	} `json:"skills"`
	Errors []struct {
		Location string `json:"location"`
		Message  string `json:"message"`
	} `json:"errors"`
}

// InspectSkills probes Qwen's HTTP Serve protocol and only requests the
// workspace catalog when the daemon advertises the workspace_skills feature.
func InspectSkills(
	ctx context.Context,
	req providers.SkillInspectionRequest,
) (providers.SkillInspection, error) {
	return inspectSkills(ctx, req, skillInspectionDependencies{
		executable: providers.InspectExecutable,
		serve:      startServe,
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
	command := commandPath(providers.Request{CommandPath: req.CommandPath}, "A3_QWEN_BIN", "qwen")
	inspection, err := deps.executable(ctx, command, req.Workdir, req.Env)
	if err != nil {
		return providers.SkillInspection{}, fmt.Errorf("inspect Qwen executable: %w", err)
	}
	inspection.Support = providers.SkillSupport{
		Catalog:     providers.SkillCatalogUnsupported,
		DisableAll:  providers.SkillEnforcementUnsupported,
		SelectOnly:  providers.SkillEnforcementUnsupported,
		DisableSome: providers.SkillEnforcementUnsupported,
		Activity:    providers.SkillActivityUnsupported,
	}
	spec := providers.CommandSpec{
		Path: inspection.Path, Env: append([]string(nil), req.Env...), Workdir: req.Workdir,
	}
	baseURL, stop, err := deps.serve(ctx, spec)
	if err != nil {
		if errors.Is(err, errServeUnsupported) {
			inspection.Diagnostics = append(inspection.Diagnostics, providers.SkillDiagnostic{
				Message: "Qwen structured Serve protocol is unavailable",
			})
			return inspection, nil
		}
		return providers.SkillInspection{}, fmt.Errorf("start Qwen skill inspector: %w", err)
	}
	defer stop()
	inspection.Support.Activity = providers.SkillActivityNative

	token := environmentValue(req.Env, "QWEN_SERVER_TOKEN")
	var capabilities struct {
		V        *int      `json:"v"`
		Features *[]string `json:"features"`
	}
	if err := getJSON(ctx, baseURL+"/capabilities", token, &capabilities); err != nil {
		return providers.SkillInspection{}, fmt.Errorf("inspect Qwen capabilities: %w", err)
	}
	if capabilities.V == nil || *capabilities.V != 1 || capabilities.Features == nil {
		return providers.SkillInspection{}, fmt.Errorf("decode Qwen capabilities: missing or unsupported v/features")
	}
	if !contains(*capabilities.Features, "workspace_skills") {
		return inspection, nil
	}

	var snapshot workspaceSkillSnapshot
	if err := getJSON(ctx, baseURL+"/workspace/skills", token, &snapshot); err != nil {
		return providers.SkillInspection{}, fmt.Errorf("inspect Qwen workspace skills: %w", err)
	}
	if err := validateWorkspaceSkillSnapshot(snapshot); err != nil {
		return providers.SkillInspection{}, err
	}
	var preheatDiagnostic string
	if !*snapshot.Initialized && contains(*capabilities.Features, "workspace_acp_preheat") {
		var preheat struct {
			Ready       *bool  `json:"ready"`
			ChannelLive *bool  `json:"channelLive"`
			DurationMS  *int64 `json:"durationMs"`
			Reason      string `json:"reason"`
			Error       string `json:"error"`
		}
		if err := requestJSON(ctx, http.MethodPost, baseURL+"/workspace/acp/preheat?timeoutMs=10000", token, &preheat); err != nil {
			return providers.SkillInspection{}, fmt.Errorf("preheat Qwen workspace: %w", err)
		}
		if err := validateWorkspacePreheat(preheat.Ready, preheat.ChannelLive, preheat.DurationMS, preheat.Reason); err != nil {
			return providers.SkillInspection{}, err
		}
		if !*preheat.Ready {
			preheatDiagnostic = "Qwen workspace ACP preheat failed"
			if preheat.Reason != "" {
				preheatDiagnostic += ": " + preheat.Reason
			}
			if preheat.Error != "" {
				preheatDiagnostic += ": " + preheat.Error
			}
		}
		if err := getJSON(ctx, baseURL+"/workspace/skills", token, &snapshot); err != nil {
			return providers.SkillInspection{}, fmt.Errorf("inspect preheated Qwen workspace skills: %w", err)
		}
		if err := validateWorkspaceSkillSnapshot(snapshot); err != nil {
			return providers.SkillInspection{}, err
		}
	}
	inspection.Support.Catalog = providers.SkillCatalogComplete
	if preheatDiagnostic != "" {
		inspection.Diagnostics = append(inspection.Diagnostics, providers.SkillDiagnostic{Message: preheatDiagnostic})
	}
	if !*snapshot.Initialized {
		inspection.Support.Catalog = providers.SkillCatalogPartial
		inspection.Diagnostics = append(inspection.Diagnostics, providers.SkillDiagnostic{
			Message: "Qwen workspace skill snapshot is not initialized",
		})
	}
	for index, skill := range *snapshot.Skills {
		switch {
		case skill.Kind == nil || *skill.Kind != "skill":
			return providers.SkillInspection{}, fmt.Errorf("decode Qwen workspace skills: skill %d missing kind", index)
		case skill.Status == nil || *skill.Status == "":
			return providers.SkillInspection{}, fmt.Errorf("decode Qwen workspace skills: skill %d missing status", index)
		case skill.Name == nil || strings.TrimSpace(*skill.Name) == "":
			return providers.SkillInspection{}, fmt.Errorf("decode Qwen workspace skills: skill %d missing name", index)
		case skill.Description == nil:
			return providers.SkillInspection{}, fmt.Errorf("decode Qwen workspace skills: skill %d missing description", index)
		case skill.Level == nil:
			return providers.SkillInspection{}, fmt.Errorf("decode Qwen workspace skills: skill %d missing level", index)
		case skill.ModelInvocable == nil:
			return providers.SkillInspection{}, fmt.Errorf("decode Qwen workspace skills: skill %d missing modelInvocable", index)
		}
		inspection.Skills = append(inspection.Skills, providers.Skill{
			Name:           *skill.Name,
			Description:    *skill.Description,
			Location:       skill.InstalledPath,
			Origin:         qwenSkillOrigin(*skill.Level),
			Enabled:        qwenSkillEnabled(*skill.Status),
			ModelInvocable: state(*skill.ModelInvocable),
		})
	}
	for _, nativeErr := range snapshot.Errors {
		if nativeErr.Message == "" {
			continue
		}
		inspection.Support.Catalog = providers.SkillCatalogPartial
		inspection.Diagnostics = append(inspection.Diagnostics, providers.SkillDiagnostic{
			Location: nativeErr.Location,
			Message:  nativeErr.Message,
		})
	}
	sort.SliceStable(inspection.Skills, func(left, right int) bool {
		if inspection.Skills[left].Name == inspection.Skills[right].Name {
			return inspection.Skills[left].Location < inspection.Skills[right].Location
		}
		return inspection.Skills[left].Name < inspection.Skills[right].Name
	})
	return inspection, nil
}

func validateWorkspacePreheat(ready, channelLive *bool, durationMS *int64, reason string) error {
	if ready == nil || channelLive == nil || durationMS == nil {
		return fmt.Errorf("decode Qwen workspace preheat: missing ready/channelLive/durationMs")
	}
	if *ready != *channelLive || *durationMS < 0 {
		return fmt.Errorf("decode Qwen workspace preheat: invalid readiness or duration")
	}
	if reason != "" && reason != "timeout" && reason != "error" {
		return fmt.Errorf("decode Qwen workspace preheat: unsupported reason %q", reason)
	}
	if *ready && reason != "" {
		return fmt.Errorf("decode Qwen workspace preheat: ready response includes reason %q", reason)
	}
	return nil
}

func validateWorkspaceSkillSnapshot(snapshot workspaceSkillSnapshot) error {
	if snapshot.V == nil || *snapshot.V != 1 || snapshot.WorkspaceCWD == nil ||
		snapshot.Initialized == nil || snapshot.Skills == nil {
		return fmt.Errorf("decode Qwen workspace skills: missing or unsupported v/workspaceCwd/initialized/skills")
	}
	return nil
}

func getJSON(ctx context.Context, url, token string, target any) error {
	return requestJSON(ctx, http.MethodGet, url, token, target)
}

func requestJSON(ctx context.Context, method, url, token string, target any) error {
	request, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		return err
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		detail, _ := io.ReadAll(io.LimitReader(response.Body, 64*1024))
		return fmt.Errorf("HTTP %s: %s", response.Status, strings.TrimSpace(string(detail)))
	}
	decoder := json.NewDecoder(io.LimitReader(response.Body, 16*1024*1024))
	if err := decoder.Decode(target); err != nil {
		return err
	}
	return nil
}

func startServe(
	ctx context.Context,
	spec providers.CommandSpec,
) (string, func(), error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, fmt.Errorf("reserve loopback port: %w", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		return "", nil, fmt.Errorf("release loopback port: %w", err)
	}

	args := []string{"serve", "--hostname", "127.0.0.1", "--port", strconv.Itoa(port), "--no-web"}
	if spec.Workdir != "" {
		args = append(args, "--workspace", spec.Workdir)
	}
	cmd := exec.CommandContext(ctx, spec.Path, args...)
	cmd.Dir = spec.Workdir
	if len(spec.Env) > 0 {
		cmd.Env = append(os.Environ(), spec.Env...)
	}
	var stderr bytes.Buffer
	cmd.Stdout = io.Discard
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return "", nil, err
	}

	done := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = cmd.Wait()
		close(done)
	}()
	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			<-done
		})
	}
	baseURL := "http://127.0.0.1:" + strconv.Itoa(port)
	startupCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	client := http.Client{Timeout: 250 * time.Millisecond}
	for {
		request, requestErr := http.NewRequestWithContext(startupCtx, http.MethodGet, baseURL+"/health", nil)
		if requestErr == nil {
			response, requestErr := client.Do(request)
			if requestErr == nil {
				_ = response.Body.Close()
				if response.StatusCode == http.StatusOK {
					return baseURL, stop, nil
				}
			}
		}
		select {
		case <-done:
			detail := strings.TrimSpace(stderr.String())
			return "", nil, qwenServeExitError(startupCtx, waitErr, detail)
		case <-startupCtx.Done():
			stop()
			return "", nil, startupCtx.Err()
		case <-ticker.C:
		}
	}
}

func qwenServeExitError(ctx context.Context, waitErr error, detail string) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if unsupportedCommandOutput(detail, "serve") {
		return fmt.Errorf("%w: %s", errServeUnsupported, detail)
	}
	if waitErr == nil {
		return errors.New("Qwen serve exited before becoming healthy")
	}
	if detail != "" {
		return fmt.Errorf("Qwen serve exited: %w (stderr: %s)", waitErr, detail)
	}
	return fmt.Errorf("Qwen serve exited: %w", waitErr)
}

// unsupportedCommandOutput recognizes only an explicit parser rejection of
// the feature probe. Other early exits remain transport/runtime failures.
func unsupportedCommandOutput(output, command string) bool {
	output = strings.ToLower(output)
	if !strings.Contains(output, strings.ToLower(command)) {
		return false
	}
	return strings.Contains(output, "unknown command") ||
		strings.Contains(output, "unknown subcommand")
}

func environmentValue(env []string, key string) string {
	value := os.Getenv(key)
	for _, entry := range env {
		entryKey, entryValue, ok := strings.Cut(entry, "=")
		if ok && entryKey == key {
			value = entryValue
		}
	}
	return value
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func qwenSkillOrigin(level string) string {
	switch level {
	case "project":
		return "project"
	case "user":
		return "user"
	case "extension":
		return "plugin"
	case "bundled":
		return "builtin"
	default:
		return ""
	}
}

func qwenSkillEnabled(status string) string {
	switch status {
	case "ok":
		return "enabled"
	case "disabled":
		return "disabled"
	default:
		return ""
	}
}

func state(enabled bool) string {
	if enabled {
		return "enabled"
	}
	return "disabled"
}

var _ providers.SkillInspector = providers.SkillInspectorFunc(InspectSkills)
