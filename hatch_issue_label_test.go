package a3_test

import (
	"os"
	"strings"
	"testing"
)

func TestHatchIssueRuleDoesNotRequireAgentLabel(t *testing.T) {
	rule, err := os.ReadFile(".hatch/_rules/004-github-issues.md")
	if err != nil {
		t.Fatalf("read GitHub issues hatch rule: %v", err)
	}

	required := []string{
		"do not add a discovery label by default",
		"Only add labels when the user asks for them",
	}
	for _, want := range required {
		if !strings.Contains(string(rule), want) {
			t.Fatalf("GitHub issues hatch rule missing %q", want)
		}
	}
	forbidden := []string{
		"add the `AGENT` label by default",
		"so autonomous agents can discover and pick them up",
	}
	for _, unwanted := range forbidden {
		if strings.Contains(string(rule), unwanted) {
			t.Fatalf("GitHub issues hatch rule still mentions %q", unwanted)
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
		if !strings.Contains(string(content), "do not add a discovery label by default") {
			t.Fatalf("generated file %s missing discovery label guidance", name)
		}
		for _, unwanted := range forbidden {
			if strings.Contains(string(content), unwanted) {
				t.Fatalf("generated file %s still mentions %q", name, unwanted)
			}
		}
	}
}
