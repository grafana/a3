package main

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/grafana/a3"
	"github.com/grafana/a3/pkg/proc/mockproc"
)

func TestCLISkillsJSONOutput(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		inspection a3.SkillInspection
		want       string
	}{
		{
			name:       "supported",
			inspection: supportedSkillInspection(),
			want: `{
  "provider": "codex",
  "command": "codex",
  "path": "/opt/codex",
  "version": "1.2.3",
  "support": {
    "catalog": "complete",
    "disableAll": "unsupported",
    "selectOnly": "unsupported",
    "disableSome": "exact",
    "extraRoots": true,
    "activity": "native"
  },
  "skills": [
    {
      "name": "review",
      "description": "Review code",
      "location": "/workspace/.agents/skills/review/SKILL.md",
      "origin": "project",
      "enabled": "enabled",
      "modelInvocable": "enabled"
    }
  ],
  "diagnostics": []
}
`,
		},
		{
			name:       "partial",
			inspection: partialSkillInspection(),
			want: `{
  "provider": "qwen",
  "command": "qwen",
  "path": "/opt/qwen",
  "version": "0.19.9",
  "support": {
    "catalog": "partial",
    "disableAll": "unsupported",
    "selectOnly": "unsupported",
    "disableSome": "unsupported",
    "extraRoots": false,
    "activity": "native"
  },
  "skills": [
    {
      "name": "plugin-review",
      "description": "Plugin review",
      "location": "/extensions/review/SKILL.md",
      "origin": "plugin",
      "enabled": "disabled",
      "modelInvocable": "disabled"
    }
  ],
  "diagnostics": [
    {
      "location": "/extensions/broken/SKILL.md",
      "message": "invalid metadata"
    }
  ]
}
`,
		},
		{
			name:       "unsupported",
			inspection: unsupportedSkillInspection(),
			want: `{
  "provider": "cursor",
  "command": "cursor-agent",
  "path": "/opt/cursor-agent",
  "version": "2.0.0",
  "support": {
    "catalog": "unsupported",
    "disableAll": "unsupported",
    "selectOnly": "unsupported",
    "disableSome": "unsupported",
    "extraRoots": false,
    "activity": "unsupported"
  },
  "skills": [],
  "diagnostics": []
}
`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			code := runWithConfig(
				[]string{"skills", "--provider", string(tt.inspection.Provider), "--json"},
				&stdout,
				&stderr,
				strings.NewReader(""),
				runConfig{inspectSkills: func(context.Context, a3.SkillInspectionRequest) (a3.SkillInspection, error) {
					return tt.inspection, nil
				}},
			)
			if code != 0 || stderr.String() != "" {
				t.Fatalf("code = %d, stderr = %q", code, stderr.String())
			}
			if stdout.String() != tt.want {
				t.Fatalf("stdout = %q, want %q", stdout.String(), tt.want)
			}
		})
	}
}

func TestCLISkillsHumanOutput(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		inspection a3.SkillInspection
		want       string
	}{
		{
			name:       "supported",
			inspection: supportedSkillInspection(),
			want: strings.Join([]string{
				"PROVIDER\tcodex",
				"COMMAND\tcodex",
				"PATH\t/opt/codex",
				"VERSION\t1.2.3",
				"SUPPORT",
				"CATALOG\tcomplete",
				"DISABLE_ALL\tunsupported",
				"SELECT_ONLY\tunsupported",
				"DISABLE_SOME\texact",
				"EXTRA_ROOTS\tyes",
				"ACTIVITY\tnative",
				"SKILLS",
				"NAME\tORIGIN\tENABLED\tMODEL_INVOCABLE\tLOCATION\tDESCRIPTION",
				"review\tproject\tenabled\tenabled\t/workspace/.agents/skills/review/SKILL.md\tReview code",
				"DIAGNOSTICS",
				"LOCATION\tMESSAGE",
				"",
			}, "\n"),
		},
		{
			name:       "partial",
			inspection: partialSkillInspection(),
			want: strings.Join([]string{
				"PROVIDER\tqwen",
				"COMMAND\tqwen",
				"PATH\t/opt/qwen",
				"VERSION\t0.19.9",
				"SUPPORT",
				"CATALOG\tpartial",
				"DISABLE_ALL\tunsupported",
				"SELECT_ONLY\tunsupported",
				"DISABLE_SOME\tunsupported",
				"EXTRA_ROOTS\tno",
				"ACTIVITY\tnative",
				"SKILLS",
				"NAME\tORIGIN\tENABLED\tMODEL_INVOCABLE\tLOCATION\tDESCRIPTION",
				"plugin-review\tplugin\tdisabled\tdisabled\t/extensions/review/SKILL.md\tPlugin review",
				"DIAGNOSTICS",
				"LOCATION\tMESSAGE",
				"/extensions/broken/SKILL.md\tinvalid metadata",
				"",
			}, "\n"),
		},
		{
			name:       "unsupported",
			inspection: unsupportedSkillInspection(),
			want: strings.Join([]string{
				"PROVIDER\tcursor",
				"COMMAND\tcursor-agent",
				"PATH\t/opt/cursor-agent",
				"VERSION\t2.0.0",
				"SUPPORT",
				"CATALOG\tunsupported",
				"DISABLE_ALL\tunsupported",
				"SELECT_ONLY\tunsupported",
				"DISABLE_SOME\tunsupported",
				"EXTRA_ROOTS\tno",
				"ACTIVITY\tunsupported",
				"SKILLS",
				"NAME\tORIGIN\tENABLED\tMODEL_INVOCABLE\tLOCATION\tDESCRIPTION",
				"DIAGNOSTICS",
				"LOCATION\tMESSAGE",
				"",
			}, "\n"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			code := runWithConfig(
				[]string{"skills", "--provider", string(tt.inspection.Provider)},
				&stdout,
				&stderr,
				strings.NewReader(""),
				runConfig{inspectSkills: func(context.Context, a3.SkillInspectionRequest) (a3.SkillInspection, error) {
					return tt.inspection, nil
				}},
			)
			if code != 0 || stderr.String() != "" {
				t.Fatalf("code = %d, stderr = %q", code, stderr.String())
			}
			if stdout.String() != tt.want {
				t.Fatalf("stdout = %q, want %q", stdout.String(), tt.want)
			}
		})
	}
}

func TestCLISkillsForwardsInspectionFlagsAndErrors(t *testing.T) {
	t.Parallel()

	var got a3.SkillInspectionRequest
	var stdout, stderr bytes.Buffer
	code := runWithConfig(
		[]string{"skills", "--provider", "codex", "--workdir", "/workspace", "--command-path", "/custom/codex"},
		&stdout,
		&stderr,
		strings.NewReader(""),
		runConfig{inspectSkills: func(_ context.Context, req a3.SkillInspectionRequest) (a3.SkillInspection, error) {
			got = req
			return a3.SkillInspection{}, errors.New("probe failed")
		}},
	)
	want := a3.SkillInspectionRequest{Provider: a3.Codex, Workdir: "/workspace", CommandPath: "/custom/codex"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("request = %#v, want %#v", got, want)
	}
	if code != 1 || !strings.Contains(stderr.String(), "probe failed") || stdout.String() != "" {
		t.Fatalf("code/stdout/stderr = %d %q %q", code, stdout.String(), stderr.String())
	}
}

func TestCLISkillsRejectsInvalidArgumentsBeforeInspection(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "missing provider", args: []string{"skills"}, want: "--provider is required"},
		{name: "positional", args: []string{"skills", "--provider", "codex", "extra"}, want: "skills accepts no positional arguments"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			called := false
			var stdout, stderr bytes.Buffer
			code := runWithConfig(tt.args, &stdout, &stderr, strings.NewReader(""), runConfig{
				inspectSkills: func(context.Context, a3.SkillInspectionRequest) (a3.SkillInspection, error) {
					called = true
					return a3.SkillInspection{}, nil
				},
			})
			if code != 2 || !strings.Contains(stderr.String(), tt.want) || stdout.String() != "" || called {
				t.Fatalf("code/stdout/stderr/called = %d %q %q %v", code, stdout.String(), stderr.String(), called)
			}
		})
	}
}

func TestRequestFlagsBuildSkillPolicy(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		args []string
		want a3.SkillPolicy
	}{
		{
			name: "only names paths roots and opt-in",
			args: []string{
				"--provider", "pi", "--skills", "only",
				"--skill", "review", "--skill", "test",
				"--skill-path", "/skills/a/SKILL.md",
				"--skill-root", "/extra", "--allow-model-only-skills",
			},
			want: a3.SkillPolicy{
				Mode: a3.SkillModeOnly,
				Skills: []a3.SkillRef{
					{Name: "review"}, {Name: "test"}, {Location: "/skills/a/SKILL.md"},
				},
				ExtraRoots: []string{"/extra"}, AllowModelOnly: true,
			},
		},
		{
			name: "none",
			args: []string{"--provider", "pi", "--skills", "none"},
			want: a3.SkillPolicy{Mode: a3.SkillModeNone},
		},
		{
			name: "default roots",
			args: []string{"--provider", "pi", "--skills", "default", "--skill-root", "/extra"},
			want: a3.SkillPolicy{ExtraRoots: []string{"/extra"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			req, err := parseRequestForTest(tt.args)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(req.Skills, tt.want) {
				t.Fatalf("policy = %#v, want %#v", req.Skills, tt.want)
			}
		})
	}
}

func TestRequestFlagsRejectInvalidSkillCombinations(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "empty mode", args: []string{"--provider", "pi", "--skills="}, want: "invalid --skills"},
		{name: "mode", args: []string{"--provider", "pi", "--skills", "some"}, want: "invalid --skills"},
		{name: "default selection", args: []string{"--provider", "pi", "--skill", "review"}, want: "default skill policy"},
		{name: "none selection", args: []string{"--provider", "pi", "--skills", "none", "--skill", "review"}, want: "none skill policy"},
		{name: "none root", args: []string{"--provider", "pi", "--skills", "none", "--skill-root", "/extra"}, want: "none skill policy"},
		{name: "only empty", args: []string{"--provider", "pi", "--skills", "only"}, want: "requires at least one"},
		{name: "except empty", args: []string{"--provider", "pi", "--skills", "except"}, want: "requires at least one"},
		{name: "empty name", args: []string{"--provider", "pi", "--skills", "only", "--skill="}, want: "--skill requires a value"},
		{name: "empty path", args: []string{"--provider", "pi", "--skills", "only", "--skill-path="}, want: "--skill-path requires a value"},
		{name: "pi skill conflict", args: []string{"--provider", "pi", "--skills", "none", "--pi-skill", "/native"}, want: "conflicts"},
		{name: "pi skill equals conflict", args: []string{"--provider", "pi", "--skills", "none", "--pi-skill=/native"}, want: "conflicts"},
		{name: "pi no-skills conflict", args: []string{"--provider", "pi", "--skills", "only", "--skill", "review", "--pi-no-skills"}, want: "conflicts"},
		{name: "pi no-skills equals conflict", args: []string{"--provider", "pi", "--skills", "only", "--skill", "review", "--pi-no-skills=false"}, want: "conflicts"},
		{name: "gemini policy conflict", args: []string{"--provider", "gemini", "--skills", "none", "--allow-model-only-skills", "--gemini-policy", "/native.toml"}, want: "conflicts"},
		{name: "gemini policy equals conflict", args: []string{"--provider", "gemini", "--skills", "none", "--allow-model-only-skills", "--gemini-policy=/native.toml"}, want: "conflicts"},
		{name: "gemini admin policy conflict", args: []string{"--provider", "gemini", "--skills", "none", "--allow-model-only-skills", "--gemini-admin-policy", "/native.toml"}, want: "conflicts"},
		{name: "gemini admin policy equals conflict", args: []string{"--provider", "gemini", "--skills", "none", "--allow-model-only-skills", "--gemini-admin-policy=/native.toml"}, want: "conflicts"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := parseRequestForTest(tt.args)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestRequestFlagsPreserveRawSkillFlagsWithZeroPolicy(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		args []string
		want []string
	}{
		{name: "pi skill", args: []string{"--provider", "pi", "--pi-skill", "/native"}, want: []string{"--skill", "/native"}},
		{name: "pi skill equals", args: []string{"--provider", "pi", "--pi-skill=/native"}, want: []string{"--skill=/native"}},
		{name: "pi no-skills", args: []string{"--provider", "pi", "--pi-no-skills"}, want: []string{"--no-skills"}},
		{name: "pi no-skills equals", args: []string{"--provider", "pi", "--pi-no-skills=false"}, want: []string{"--no-skills=false"}},
		{name: "gemini policy", args: []string{"--provider", "gemini", "--gemini-policy", "/native.toml"}, want: []string{"--policy", "/native.toml"}},
		{name: "gemini policy equals", args: []string{"--provider", "gemini", "--gemini-policy=/native.toml"}, want: []string{"--policy=/native.toml"}},
		{name: "gemini admin policy", args: []string{"--provider", "gemini", "--gemini-admin-policy", "/native.toml"}, want: []string{"--admin-policy", "/native.toml"}},
		{name: "gemini admin policy equals", args: []string{"--provider", "gemini", "--gemini-admin-policy=/native.toml"}, want: []string{"--admin-policy=/native.toml"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			req, err := parseRequestForTest(tt.args)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(req.ExtraArgs, tt.want) || !reflect.DeepEqual(req.Skills, a3.SkillPolicy{}) {
				t.Fatalf("request = %#v, want raw args %#v and zero policy", req, tt.want)
			}
		})
	}
}

func TestCLIRejectsInvalidSkillFlagsBeforeProviderStartup(t *testing.T) {
	mockClaude, cleanup := mockproc.New("claude")
	defer cleanup()
	t.Setenv("A3_CLAUDE_BIN", mockClaude.Command)

	for _, command := range []string{"ask", "run"} {
		t.Run(command, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := runWithConfig(
				[]string{command, "--provider", "claude", "--skills", "only", "prompt"},
				&stdout,
				&stderr,
				strings.NewReader(""),
				runConfig{},
			)
			if code != 2 || !strings.Contains(stderr.String(), "requires at least one skill") {
				t.Fatalf("code/stdout/stderr = %d %q %q", code, stdout.String(), stderr.String())
			}
		})
	}
	calls, err := mockClaude.Calls()
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 0 {
		t.Fatalf("provider calls = %#v, want none", calls)
	}
}

func supportedSkillInspection() a3.SkillInspection {
	return a3.SkillInspection{
		Provider: a3.Codex, Command: "codex", Path: "/opt/codex", Version: "1.2.3",
		Support: a3.SkillSupport{
			Catalog: a3.SkillCatalogComplete, DisableAll: a3.SkillEnforcementUnsupported,
			SelectOnly: a3.SkillEnforcementUnsupported, DisableSome: a3.SkillEnforcementExact,
			ExtraRoots: true, Activity: a3.SkillActivityNative,
		},
		Skills: []a3.Skill{{
			Name: "review", Description: "Review code", Location: "/workspace/.agents/skills/review/SKILL.md",
			Origin: a3.SkillOriginProject, Enabled: a3.SkillStateEnabled, ModelInvocable: a3.SkillStateEnabled,
		}},
	}
}

func partialSkillInspection() a3.SkillInspection {
	return a3.SkillInspection{
		Provider: a3.Qwen, Command: "qwen", Path: "/opt/qwen", Version: "0.19.9",
		Support: a3.SkillSupport{
			Catalog: a3.SkillCatalogPartial, DisableAll: a3.SkillEnforcementUnsupported,
			SelectOnly: a3.SkillEnforcementUnsupported, DisableSome: a3.SkillEnforcementUnsupported,
			Activity: a3.SkillActivityNative,
		},
		Skills: []a3.Skill{{
			Name: "plugin-review", Description: "Plugin review", Location: "/extensions/review/SKILL.md",
			Origin: a3.SkillOriginPlugin, Enabled: a3.SkillStateDisabled, ModelInvocable: a3.SkillStateDisabled,
		}},
		Diagnostics: []a3.SkillDiagnostic{{Location: "/extensions/broken/SKILL.md", Message: "invalid metadata"}},
	}
}

func unsupportedSkillInspection() a3.SkillInspection {
	return a3.SkillInspection{
		Provider: a3.Cursor, Command: "cursor-agent", Path: "/opt/cursor-agent", Version: "2.0.0",
		Support: a3.SkillSupport{
			Catalog: a3.SkillCatalogUnsupported, DisableAll: a3.SkillEnforcementUnsupported,
			SelectOnly: a3.SkillEnforcementUnsupported, DisableSome: a3.SkillEnforcementUnsupported,
			Activity: a3.SkillActivityUnsupported,
		},
	}
}
