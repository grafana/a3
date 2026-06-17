package exp_a3_test

import (
	"os"
	"strings"
	"testing"
)

func TestHatchIssueRuleAddsAgentLabelByDefault(t *testing.T) {
	rule, err := os.ReadFile(".hatch/_rules/004-github-issues.md")
	if err != nil {
		t.Fatalf("read GitHub issues hatch rule: %v", err)
	}

	required := []string{
		"add the `AGENT` label by default",
		"unless the user explicitly asks not to",
	}
	for _, want := range required {
		if !strings.Contains(string(rule), want) {
			t.Fatalf("GitHub issues hatch rule missing %q", want)
		}
	}

	generatedFiles := []string{
		"AGENTS.md",
		"CLAUDE.md",
		".github/copilot-instructions.md",
	}
	for _, name := range generatedFiles {
		content, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read generated file %s: %v", name, err)
		}
		if !strings.Contains(string(content), "add the `AGENT` label by default") {
			t.Fatalf("generated file %s missing AGENT label guidance", name)
		}
	}
}
