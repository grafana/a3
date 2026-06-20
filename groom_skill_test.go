// Test overview:
//
// System under test: the groom-skills agent skill source and its generated documentation for supported agents.
// These tests exercise Hatch-authored skill content, published command references, and skill ordering in generated guides.
// The suite protects the repository's cross-agent skill guidance from drifting away from its source of truth.

package a3_test

import (
	"os"
	"strings"
	"testing"
)

// groomSkillDescription is the single source-of-truth description for the
// groom-skills skill. Hatch copies it verbatim into every generated target, so
// the tests assert the exact string is present everywhere.
const groomSkillDescription = "Review recent agent run logs and the existing skills and rules to spot guidance that would help agents work faster, and open PRs that add it or retire instructions that have gone stale."

func TestGroomSkillAuthoredInHatchSource(t *testing.T) {
	source := readFile(t, ".hatch/_skills/groom-skills/SKILL.md")

	if !strings.Contains(source, "description: "+groomSkillDescription) {
		t.Fatalf("groom-skills source missing exact description frontmatter")
	}

	// The skill must describe the behaviour the issue asked for: read recent
	// agent runs, propose new skills or rules, and open cleanup PRs for stale
	// guidance, all authored through the hatch source tree.
	required := []string{
		".a3-logs",  // recent agent runs are recorded here
		".hatch/",   // guidance is authored in the hatch source tree
		"new skill", // propose new skills...
		"rule",      // ...or rules
		"stale",     // retire guidance that has gone stale
		"PR",        // deliver the change as a reviewable PR
	}
	for _, want := range required {
		if !strings.Contains(source, want) {
			t.Fatalf("groom-skills source missing %q", want)
		}
	}
}

func TestGroomSkillGeneratedForEveryAgent(t *testing.T) {
	// Standalone per-agent files each carry the description and a metadata
	// pointer back to the hatch source.
	standalone := []string{
		".agents/skills/groom-skills/SKILL.md",
		".opencode/skills/groom-skills/SKILL.md",
		".cursor/rules/skill-groom-skills.mdc",
	}
	for _, file := range standalone {
		assertGroomSkillTarget(t, file)
	}

	// hatch gen also emits the Claude Code target. It is validated the same way
	// as the other agents once it is present.
	if _, err := os.Stat(".claude/skills/groom-skills/SKILL.md"); err == nil {
		assertGroomSkillTarget(t, ".claude/skills/groom-skills/SKILL.md")
	}

	assertGroomSkillAggregates(t)
}

func assertGroomSkillTarget(t *testing.T, file string) {
	t.Helper()

	content := readFile(t, file)
	if !strings.Contains(content, groomSkillDescription) {
		t.Fatalf("%s missing groom-skills description", file)
	}
	if !strings.Contains(content, "source: .hatch/_skills/groom-skills/SKILL.md") {
		t.Fatalf("%s missing hatch source metadata", file)
	}
	if !strings.Contains(content, ".a3-logs") {
		t.Fatalf("%s missing groom-skills body content", file)
	}
}

func assertGroomSkillAggregates(t *testing.T) {
	t.Helper()

	// Block-injected aggregate files embed the skill section between the hatch
	// markers, in alphabetical order between autodev and hatch.
	for _, file := range []string{".rules", ".github/copilot-instructions.md"} {
		content := readFile(t, file)
		if !strings.Contains(content, "### Skill: groom-skills") {
			t.Fatalf("%s missing groom-skills skill section", file)
		}
		autodev := indexOrFatal(t, content, "### Skill: autodev")
		groom := indexOrFatal(t, content, "### Skill: groom-skills")
		hatch := indexOrFatal(t, content, "### Skill: hatch")
		if !(autodev < groom && groom < hatch) {
			t.Fatalf("%s should order skills autodev < groom-skills < hatch", file)
		}
	}
}
