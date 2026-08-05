package providers

import (
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestNormalizeToolActivityUsesExactNativeSkillEvidence(t *testing.T) {
	t.Parallel()

	got := NormalizeToolActivity(NativeToolActivity{
		ID:        "claude:tool-1",
		Name:      "Skill",
		Status:    "running",
		Input:     map[string]any{"skill": "documents"},
		SkillTool: "Skill",
	})
	want := Activity{
		ID:     "claude:tool-1",
		Kind:   "skill",
		Status: "running",
		Label:  "documents",
		Detail: `{"skill":"documents"}`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("activity = %#v, want %#v", got, want)
	}

	notSkill := NormalizeToolActivity(NativeToolActivity{
		ID:        "claude:tool-2",
		Name:      "SkillReader",
		Status:    "running",
		SkillTool: "Skill",
	})
	if notSkill.Kind == "skill" {
		t.Fatalf("near-match activity kind = %q, want non-skill", notSkill.Kind)
	}
}

func TestNormalizeToolActivityClassifiesGenericTools(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		want string
	}{
		{name: "run_shell_command", want: "command"},
		{name: "write_file", want: "file-change"},
		{name: "web_search", want: "web-search"},
		{name: "delegate_task", want: "delegated-agent"},
		{name: "view_image", want: "image"},
		{name: "read", want: "tool"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := NormalizeToolActivity(NativeToolActivity{Name: tt.name})
			if got.Kind != tt.want {
				t.Fatalf("kind = %q, want %q", got.Kind, tt.want)
			}
		})
	}
}

func TestBoundedActivityDetailPreservesUTF8(t *testing.T) {
	t.Parallel()

	detail := BoundedActivityDetail(strings.Repeat("a", maxActivityDetailBytes-1) + "界tail")
	if !utf8.ValidString(detail) {
		t.Fatalf("detail is invalid UTF-8: %q", detail)
	}
	if want := strings.Repeat("a", maxActivityDetailBytes-1) + "…"; detail != want {
		t.Fatalf("detail = %q, want bounded detail", detail)
	}
}
