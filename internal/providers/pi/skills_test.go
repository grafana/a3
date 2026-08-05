package pi

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/grafana/a3/internal/providers"
)

func TestInspectSkillsFiltersStructuredSkillCommands(t *testing.T) {
	t.Parallel()

	probe := skillFeatureProbe{
		root: "/tmp/a3-pi-probe",
		skills: []providers.Skill{
			{Name: "a3-probe-one", Location: "/tmp/a3-pi-probe/one/SKILL.md"},
			{Name: "a3-probe-two", Location: "/tmp/a3-pi-probe/two/SKILL.md"},
		},
		cleanup: func() error { return nil },
	}
	baseCommands := []Command{
		{Name: "skill:zeta", Description: "Z", Source: "skill", Location: "user", Path: "/user/zeta/SKILL.md"},
		{Name: "fix", Description: "Fix", Source: "prompt", Location: "project", Path: "/workspace/fix.md"},
		{Name: "skill:alpha", Description: "A", Source: "skill", Location: "project", Path: "/workspace/alpha/SKILL.md"},
	}
	probeCommands := []Command{
		{Name: "skill:a3-probe-one", Source: "skill", Location: "path", Path: probe.skills[0].Location},
		{Name: "skill:a3-probe-two", Source: "skill", Location: "path", Path: probe.skills[1].Location},
	}
	var calls [][]string
	deps := skillInspectionDependencies{
		executable: func(context.Context, string, string, []string) (providers.SkillInspection, error) {
			return providers.SkillInspection{Command: "pi", Path: "/resolved/pi", Version: "0.50.2"}, nil
		},
		commands: func(_ context.Context, spec providers.CommandSpec) ([]Command, []providers.SkillDiagnostic, error) {
			calls = append(calls, append([]string(nil), spec.Args...))
			if spec.Path != "/resolved/pi" || !reflect.DeepEqual(spec.Env, []string{"PI_TEST=1"}) || spec.Workdir != "/workspace" {
				t.Fatalf("RPC spec = %#v", spec)
			}
			switch {
			case reflect.DeepEqual(spec.Args, []string{"--mode", "rpc"}):
				return baseCommands, []providers.SkillDiagnostic{{Message: "native warning"}}, nil
			case reflect.DeepEqual(spec.Args, []string{"--mode", "rpc", "--no-skills"}):
				return []Command{{Name: "fix", Source: "prompt"}}, nil, nil
			case reflect.DeepEqual(spec.Args, []string{
				"--mode", "rpc", "--no-skills",
				"--skill", probe.skills[0].Location,
				"--skill", probe.skills[1].Location,
			}):
				return probeCommands, nil, nil
			case reflect.DeepEqual(spec.Args, []string{"--mode", "rpc", "--skill", probe.root}):
				return append(append([]Command(nil), baseCommands...), probeCommands...), nil, nil
			default:
				t.Fatalf("unexpected RPC args: %#v", spec.Args)
				return nil, nil, nil
			}
		},
		probe: func() (skillFeatureProbe, error) { return probe, nil },
	}
	got, err := inspectSkills(context.Background(), providers.SkillInspectionRequest{
		CommandPath: "pi", Workdir: "/workspace", Env: []string{"PI_TEST=1"},
	}, deps)
	if err != nil {
		t.Fatal(err)
	}
	want := providers.SkillInspection{
		Command: "pi", Path: "/resolved/pi", Version: "0.50.2",
		Support: providers.SkillSupport{
			Catalog: providers.SkillCatalogComplete, DisableAll: providers.SkillEnforcementExact,
			SelectOnly: providers.SkillEnforcementExact, DisableSome: providers.SkillEnforcementExact,
			ExtraRoots: true, Activity: providers.SkillActivityUnsupported,
		},
		Skills: []providers.Skill{
			{Name: "alpha", Description: "A", Location: "/workspace/alpha/SKILL.md", Origin: "project", Enabled: "enabled"},
			{Name: "zeta", Description: "Z", Location: "/user/zeta/SKILL.md", Origin: "user", Enabled: "enabled"},
		},
		Diagnostics: []providers.SkillDiagnostic{{Message: "native warning"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("inspection = %#v, want %#v", got, want)
	}
	if len(calls) != 4 {
		t.Fatalf("Pi structured probe calls = %#v, want catalog plus three policy probes", calls)
	}
}

func TestInspectSkillsReportsIneffectivePiPolicyControlsAsUnsupported(t *testing.T) {
	t.Parallel()

	probe := skillFeatureProbe{
		root:    "/tmp/a3-pi-probe",
		skills:  []providers.Skill{{Name: "a3-probe", Location: "/tmp/a3-pi-probe/probe/SKILL.md"}},
		cleanup: func() error { return nil },
	}
	base := []Command{{
		Name: "skill:review", Source: "skill", Location: "project", Path: "/workspace/review/SKILL.md",
	}}
	deps := skillInspectionDependencies{
		executable: func(context.Context, string, string, []string) (providers.SkillInspection, error) {
			return providers.SkillInspection{Command: "pi", Path: "/pi"}, nil
		},
		commands: func(context.Context, providers.CommandSpec) ([]Command, []providers.SkillDiagnostic, error) {
			return base, nil, nil
		},
		probe: func() (skillFeatureProbe, error) { return probe, nil },
	}

	got, err := inspectSkills(context.Background(), providers.SkillInspectionRequest{}, deps)
	if err != nil {
		t.Fatal(err)
	}
	want := providers.SkillSupport{
		Catalog: providers.SkillCatalogComplete, DisableAll: providers.SkillEnforcementUnsupported,
		SelectOnly: providers.SkillEnforcementUnsupported, DisableSome: providers.SkillEnforcementUnsupported,
		Activity: providers.SkillActivityUnsupported,
	}
	if !reflect.DeepEqual(got.Support, want) {
		t.Fatalf("support = %#v, want honestly unsupported controls %#v", got.Support, want)
	}
	if len(got.Diagnostics) < 2 {
		t.Fatalf("diagnostics = %#v, want ineffective flag probe diagnostics", got.Diagnostics)
	}
}

func TestInspectRPCCommandsClassifiesUnsupportedSkillFlags(t *testing.T) {
	t.Parallel()

	path := t.TempDir() + "/pi"
	if err := os.WriteFile(path, []byte("#!/bin/sh\nprintf '%s\\n' 'unknown option: --no-skills' >&2\nexit 2\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, _, err := inspectRPCCommands(context.Background(), providers.CommandSpec{
		Path: path,
		Args: []string{"--mode", "rpc", "--no-skills"},
	})
	if !errors.Is(err, errSkillFlagsUnsupported) {
		t.Fatalf("inspectRPCCommands error = %v, want errSkillFlagsUnsupported", err)
	}
}

func TestInspectSkillsReportsOldPiAsUnsupported(t *testing.T) {
	t.Parallel()

	deps := skillInspectionDependencies{
		executable: func(context.Context, string, string, []string) (providers.SkillInspection, error) {
			return providers.SkillInspection{Command: "pi", Path: "/pi"}, nil
		},
		commands: func(context.Context, providers.CommandSpec) ([]Command, []providers.SkillDiagnostic, error) {
			return nil, nil, ErrGetCommandsUnsupported
		},
	}
	got, err := inspectSkills(context.Background(), providers.SkillInspectionRequest{}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if got.Support.Catalog != providers.SkillCatalogUnsupported || got.Support.DisableAll != providers.SkillEnforcementUnsupported || len(got.Diagnostics) != 1 {
		t.Fatalf("inspection = %#v, want unsupported with diagnostic", got)
	}
}

func TestInspectSkillsRejectsMalformedSkillCommands(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		command Command
		want    string
	}{
		{name: "name", command: Command{Name: "review", Source: "skill", Location: "project"}, want: "skill:"},
		{name: "path", command: Command{Name: "skill:review", Source: "skill", Location: "project"}, want: "path"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			deps := skillInspectionDependencies{
				executable: func(context.Context, string, string, []string) (providers.SkillInspection, error) {
					return providers.SkillInspection{Command: "pi", Path: "/pi"}, nil
				},
				commands: func(context.Context, providers.CommandSpec) ([]Command, []providers.SkillDiagnostic, error) {
					return []Command{tt.command}, nil, nil
				},
			}
			_, err := inspectSkills(context.Background(), providers.SkillInspectionRequest{}, deps)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want malformed skill command %s context", err, tt.want)
			}
		})
	}
}

func TestApplySkillPolicyBuildsExactPiRegistry(t *testing.T) {
	t.Parallel()

	catalog := []providers.Skill{
		{Name: "review", Location: "/skills/review/SKILL.md"},
		{Name: "test", Location: "/skills/test/SKILL.md"},
	}
	tests := []struct {
		name         string
		policy       providers.SkillPolicy
		wantArgs     []string
		wantExpected []providers.Skill
	}{
		{
			name: "none", policy: providers.SkillPolicy{Mode: "none"},
			wantArgs: []string{"--mode", "rpc", "--no-skills"}, wantExpected: []providers.Skill{},
		},
		{
			name: "only resolves name", policy: providers.SkillPolicy{Mode: "only", Skills: []providers.SkillRef{{Name: "review"}}},
			wantArgs:     []string{"--mode", "rpc", "--no-skills", "--skill", "/skills/review/SKILL.md"},
			wantExpected: []providers.Skill{{Name: "review", Location: "/skills/review/SKILL.md"}},
		},
		{
			name: "except resolves location", policy: providers.SkillPolicy{Mode: "except", Skills: []providers.SkillRef{{Location: "/skills/review/SKILL.md"}}},
			wantArgs:     []string{"--mode", "rpc", "--no-skills", "--skill", "/skills/test/SKILL.md"},
			wantExpected: []providers.Skill{{Name: "test", Location: "/skills/test/SKILL.md"}},
		},
		{
			name: "extra root", policy: providers.SkillPolicy{ExtraRoots: []string{"/skills/additional"}},
			wantArgs: []string{"--mode", "rpc", "--skill", "/skills/additional"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec, expected, err := ApplySkillPolicy(
				providers.CommandSpec{Args: []string{"--mode", "rpc"}}, tt.policy, catalog,
			)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(spec.Args, tt.wantArgs) || !reflect.DeepEqual(expected, tt.wantExpected) {
				t.Fatalf("args/expected = %#v %#v, want %#v %#v", spec.Args, expected, tt.wantArgs, tt.wantExpected)
			}
		})
	}
}

func TestApplyAndVerifySkillPolicyRejectsWeakenedGuarantees(t *testing.T) {
	t.Parallel()

	catalog := []providers.Skill{
		{Name: "review", Location: "/one/review/SKILL.md"},
		{Name: "review", Location: "/two/review/SKILL.md"},
	}
	_, _, err := ApplySkillPolicy(providers.CommandSpec{}, providers.SkillPolicy{
		Mode: "only", Skills: []providers.SkillRef{{Name: "review"}},
	}, catalog)
	if !errors.Is(err, providers.ErrSkillPolicyUnsupported) || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("ambiguous error = %v", err)
	}
	_, _, err = ApplySkillPolicy(providers.CommandSpec{}, providers.SkillPolicy{
		Mode: "only", Skills: []providers.SkillRef{{Location: "/one/review/SKILL.md"}}, ExtraRoots: []string{"/extra"},
	}, catalog)
	if !errors.Is(err, providers.ErrSkillPolicyUnsupported) || !strings.Contains(err.Error(), "extra roots") {
		t.Fatalf("extra roots error = %v", err)
	}

	expected := []providers.Skill{{Name: "review", Location: "/one/review/SKILL.md"}}
	actual := []Command{
		{Name: "skill:review", Source: "skill", Location: "path", Path: "/one/review/SKILL.md"},
		{Name: "skill:injected", Source: "skill", Location: "path", Path: "/extension/injected/SKILL.md"},
	}
	err = VerifySkillRegistry(actual, expected)
	if !errors.Is(err, providers.ErrSkillPolicyUnsupported) || !strings.Contains(err.Error(), "unexpected") {
		t.Fatalf("verification error = %v, want unexpected injected skill", err)
	}
}

func TestBuildRejectsTypedAndRawPiSkillConfiguration(t *testing.T) {
	t.Parallel()

	for _, args := range [][]string{{"--no-skills"}, {"--no-skills=false"}, {"--skill", "/skills/review"}, {"--skill=/skills/review"}} {
		_, err := Build(providers.Request{
			Skills: providers.SkillPolicy{Mode: "none"}, ExtraArgs: args,
		})
		if !errors.Is(err, providers.ErrSkillPolicyUnsupported) || !strings.Contains(err.Error(), "conflicts") {
			t.Fatalf("args %v error = %v, want skill conflict", args, err)
		}
	}
}
