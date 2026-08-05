// Test overview:
//
// System under test: the Codex app-server structured skill inspector.
// These tests exercise the initialize/skills-list protocol, catalog mapping,
// warning preservation, unsupported old binaries, and malformed responses.

package codexapp

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestSkillInspectorUsesStructuredCatalogAndPreservesWarnings(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	var got SkillInspection
	var gotErr error
	inspector := NewSkillInspector(&stdin, "/workspace", SkillInspectorCallbacks{
		Complete: func(inspection SkillInspection) { got = inspection },
		Error:    func(err error) { gotErr = err },
	})
	if err := inspector.Start(); err != nil {
		t.Fatal(err)
	}
	assertRPC(t, rpcLines(t, stdin.String())[0], "initialize", map[string]any{
		"clientInfo":   map[string]any{"name": "a3", "title": "a3", "version": "devel"},
		"capabilities": map[string]any{"experimentalApi": true},
	})

	inspector.HandleLine(`{"id":1,"result":{}}`)
	lines := rpcLines(t, stdin.String())
	if lines[1]["method"] != "initialized" {
		t.Fatalf("second message = %#v, want initialized", lines[1])
	}
	assertRPC(t, lines[2], "skills/extraRoots/set", map[string]any{
		"extraRoots": []any{},
	})
	inspector.HandleLine(`{"id":2,"result":{}}`)
	lines = rpcLines(t, stdin.String())
	assertRPC(t, lines[3], "skills/list", map[string]any{
		"cwds":        []any{"/workspace"},
		"forceReload": true,
	})

	inspector.HandleLine(`{"method":"configWarning","params":{"summary":"invalid config","details":"ignored entry","path":"/workspace/.codex/config.toml"}}`)
	inspector.HandleLine(`{"id":3,"result":{"data":[{"cwd":"/workspace","skills":[{"name":"zeta","description":"last","path":"/skills/zeta/SKILL.md","scope":"system","enabled":false},{"name":"alpha","description":"first","path":"/workspace/.agents/skills/alpha/SKILL.md","scope":"repo","enabled":true},{"name":"alpha","description":"other","path":"/home/me/.agents/skills/alpha/SKILL.md","scope":"user","enabled":true}],"errors":[{"path":"/skills/broken/SKILL.md","message":"invalid frontmatter"}]}]}}`)

	if gotErr != nil {
		t.Fatalf("inspection error = %v", gotErr)
	}
	wantSkills := []InspectedSkill{
		{Name: "alpha", Description: "other", Location: "/home/me/.agents/skills/alpha/SKILL.md", Origin: "user", Enabled: "enabled"},
		{Name: "alpha", Description: "first", Location: "/workspace/.agents/skills/alpha/SKILL.md", Origin: "project", Enabled: "enabled"},
		{Name: "zeta", Description: "last", Location: "/skills/zeta/SKILL.md", Origin: "builtin", Enabled: "disabled"},
	}
	if !got.Supported || !got.ExtraRoots || !got.Partial || !reflect.DeepEqual(got.Skills, wantSkills) {
		t.Fatalf("inspection = %#v, want skills %#v", got, wantSkills)
	}
	wantDiagnostics := []SkillDiagnostic{
		{Location: "/workspace/.codex/config.toml", Message: "invalid config: ignored entry"},
		{Location: "/skills/broken/SKILL.md", Message: "invalid frontmatter"},
	}
	if !reflect.DeepEqual(got.Diagnostics, wantDiagnostics) {
		t.Fatalf("diagnostics = %#v, want %#v", got.Diagnostics, wantDiagnostics)
	}
}

func TestSkillInspectorTreatsMissingMethodAsUnsupported(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	var got SkillInspection
	var gotErr error
	inspector := NewSkillInspector(&stdin, "/workspace", SkillInspectorCallbacks{
		Complete: func(inspection SkillInspection) { got = inspection },
		Error:    func(err error) { gotErr = err },
	})
	if err := inspector.Start(); err != nil {
		t.Fatal(err)
	}
	inspector.HandleLine(`{"id":1,"result":{}}`)
	inspector.HandleLine(`{"method":"configWarning","params":{"summary":"legacy config warning","path":"/workspace/.codex/config.toml"}}`)
	inspector.HandleLine(`{"id":2,"error":{"code":-32601,"message":"Method not found"}}`)
	inspector.HandleLine(`{"id":3,"error":{"code":-32601,"message":"Method not found"}}`)

	if gotErr != nil || got.Supported || got.ExtraRoots || got.Skills != nil {
		t.Fatalf("inspection = %#v, error = %v", got, gotErr)
	}
	wantDiagnostics := []SkillDiagnostic{{
		Location: "/workspace/.codex/config.toml",
		Message:  "legacy config warning",
	}}
	if !reflect.DeepEqual(got.Diagnostics, wantDiagnostics) {
		t.Fatalf("diagnostics = %#v, want %#v", got.Diagnostics, wantDiagnostics)
	}
}

func TestSkillInspectorRejectsMalformedCatalog(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	var gotErr error
	inspector := NewSkillInspector(&stdin, "/workspace", SkillInspectorCallbacks{
		Error: func(err error) { gotErr = err },
	})
	if err := inspector.Start(); err != nil {
		t.Fatal(err)
	}
	inspector.HandleLine(`{"id":1,"result":{}}`)
	inspector.HandleLine(`{"id":2,"result":{}}`)
	inspector.HandleLine(`{"id":3,"result":{"unexpected":true}}`)

	if gotErr == nil || !strings.Contains(gotErr.Error(), "skills/list") {
		t.Fatalf("error = %v, want malformed skills/list error", gotErr)
	}
	if !errors.Is(gotErr, ErrMalformedSkillsList) {
		t.Fatalf("error = %v, want ErrMalformedSkillsList", gotErr)
	}
}

func TestSkillInspectorRejectsOmittedRequiredCatalogFields(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		result string
	}{
		{
			name:   "entry skills",
			result: `{"data":[{"cwd":"/workspace","errors":[]}]}`,
		},
		{
			name:   "entry errors",
			result: `{"data":[{"cwd":"/workspace","skills":[]}]}`,
		},
		{
			name:   "skill enabled",
			result: `{"data":[{"cwd":"/workspace","skills":[{"name":"review","description":"Review","path":"/skills/review/SKILL.md","scope":"user"}],"errors":[]}]}`,
		},
		{
			name:   "skill name",
			result: `{"data":[{"cwd":"/workspace","skills":[{"description":"Review","path":"/skills/review/SKILL.md","scope":"user","enabled":true}],"errors":[]}]}`,
		},
		{
			name:   "skill path",
			result: `{"data":[{"cwd":"/workspace","skills":[{"name":"review","description":"Review","scope":"user","enabled":true}],"errors":[]}]}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdin bytes.Buffer
			var gotErr error
			inspector := NewSkillInspector(&stdin, "/workspace", SkillInspectorCallbacks{
				Error: func(err error) { gotErr = err },
			})
			if err := inspector.Start(); err != nil {
				t.Fatal(err)
			}
			inspector.HandleLine(`{"id":1,"result":{}}`)
			inspector.HandleLine(`{"id":2,"result":{}}`)
			inspector.HandleLine(`{"id":3,"result":` + tt.result + `}`)
			if !errors.Is(gotErr, ErrMalformedSkillsList) {
				t.Fatalf("error = %v, want ErrMalformedSkillsList", gotErr)
			}
		})
	}
}
