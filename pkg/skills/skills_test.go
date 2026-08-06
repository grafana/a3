package skills_test

import (
	"reflect"
	"testing"

	"github.com/grafana/a3"
	"github.com/grafana/a3/pkg/skills"
)

func TestPolicyHelpers(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		policy a3.SkillPolicy
		want   a3.SkillPolicy
	}{
		{
			name:   "allow selects only the named skills",
			policy: skills.Allow("review", "deploy"),
			want:   a3.SkillPolicy{Mode: a3.SkillModeOnly, Skills: []string{"review", "deploy"}},
		},
		{
			name:   "deny keeps every skill except the named ones",
			policy: skills.Deny("review", "deploy"),
			want:   a3.SkillPolicy{Mode: a3.SkillModeExcept, Skills: []string{"review", "deploy"}},
		},
		{
			name:   "none requests an empty skill registry",
			policy: skills.None(),
			want:   a3.SkillPolicy{Mode: a3.SkillModeNone},
		},
		{
			name:   "default preserves provider skill behavior",
			policy: skills.Default(),
			want:   a3.SkillPolicy{Mode: a3.SkillModeDefault},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if !reflect.DeepEqual(test.policy, test.want) {
				t.Fatalf("policy = %#v, want %#v", test.policy, test.want)
			}
		})
	}
}

func TestDefaultEqualsZeroPolicy(t *testing.T) {
	t.Parallel()
	if !reflect.DeepEqual(skills.Default(), a3.SkillPolicy{}) {
		t.Fatalf("skills.Default() = %#v, want the zero policy", skills.Default())
	}
}
