// Test overview:
//
// System under test: the install-a3 skill source and its generated command documentation.
// These tests exercise Hatch skill authorship, supported install paths, provider tool setup, and generated agent references.
// The suite protects the installation workflow from becoming inconsistent across agent surfaces.

package a3_test

import (
	"os"
	"strings"
	"testing"
)

const installA3SkillDescription = "Install and configure grafana/a3 in another repository so coding agents can run from GitHub issues, prompts, or task files."

func TestInstallA3SkillAuthoredInHatchSource(t *testing.T) {
	source := readFile(t, ".hatch/_skills/install-a3/SKILL.md")

	if !strings.Contains(source, "description: "+installA3SkillDescription) {
		t.Fatalf("install-a3 source missing exact description frontmatter")
	}

	required := []string{
		"gh label create AGENT",
		"working...",
		"uses: grafana/a3@v0.5.0",
		"on:\n  issues:\n    types: [labeled]",
		"github.event.label.name == 'AGENT'",
		"GH_TOKEN: ${{ github.token }}",
		"ANTHROPIC_API_KEY",
		"provider: claude",
		"install-provider-tools: claude",
		"provider: codex",
		"install-provider-tools: codex",
		"provider: pi",
		"install-provider-tools: pi",
		"--pi-provider",
		"JSONL RPC",
		"--pi-no-approve",
		"execute arbitrary code",
		"install-provider-tools: all",
		"prompt-file",
		"task-file",
		"id-token: write",
		"Vault",
		".a3/prompts/issue-agent.md",
		"offer to help",
	}
	for _, want := range required {
		if !strings.Contains(source, want) {
			t.Fatalf("install-a3 source missing %q", want)
		}
	}

	if strings.Contains(source, "thinking...") {
		t.Fatalf("install-a3 source still mentions the old thinking label")
	}
}

func TestInstallA3SkillGeneratedForEveryAgent(t *testing.T) {
	standalone := []string{
		".agents/skills/install-a3/SKILL.md",
		".opencode/skills/install-a3/SKILL.md",
		".cursor/rules/skill-install-a3.mdc",
	}
	for _, file := range standalone {
		assertInstallA3SkillTarget(t, file)
	}

	if _, err := os.Stat(".claude/skills/install-a3/SKILL.md"); err == nil {
		assertInstallA3SkillTarget(t, ".claude/skills/install-a3/SKILL.md")
	}

	assertInstallA3SkillAggregates(t)
}

func assertInstallA3SkillTarget(t *testing.T, file string) {
	t.Helper()

	content := readFile(t, file)
	if !strings.Contains(content, installA3SkillDescription) {
		t.Fatalf("%s missing install-a3 description", file)
	}
	if !strings.Contains(content, "source: .hatch/_skills/install-a3/SKILL.md") {
		t.Fatalf("%s missing hatch source metadata", file)
	}
	if !strings.Contains(content, "uses: grafana/a3@v0.5.0") {
		t.Fatalf("%s missing install-a3 body content", file)
	}
}

func assertInstallA3SkillAggregates(t *testing.T) {
	t.Helper()

	for _, file := range []string{".rules", ".github/copilot-instructions.md"} {
		content := readFile(t, file)
		if !strings.Contains(content, "### Skill: install-a3") {
			t.Fatalf("%s missing install-a3 skill section", file)
		}
		autodev := indexOrFatal(t, content, "### Skill: autodev")
		groom := indexOrFatal(t, content, "### Skill: groom-skills")
		install := indexOrFatal(t, content, "### Skill: install-a3")
		hatch := indexOrFatal(t, content, "### Skill: hatch")
		if !(autodev < groom && groom < install && install < hatch) {
			t.Fatalf("%s should order skills autodev < groom-skills < install-a3 < hatch", file)
		}
	}
}
