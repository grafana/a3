package a3_test

import (
	"strings"
	"testing"
)

// The project keeps a single source of truth for agent guidance under
// .hatch/ and generates native files for every coding agent. A new rule
// must instruct agents to suffix generated issue and PR titles, and to sign
// the comments they post, with [by grafana/a3/claude].
func TestHatchRuleSuffixesGeneratedIssuesAndPRs(t *testing.T) {
	const (
		heading = "# 005 Issue and PR Suffix"
		marker  = "[by grafana/a3/claude]"
	)

	source := readFile(t, ".hatch/_rules/005-issue-and-pr-suffix.md")
	for _, want := range []string{heading, marker, "issue", "pull request", "comment"} {
		if !strings.Contains(source, want) {
			t.Fatalf("hatch rule source missing %q", want)
		}
	}

	// hatch regenerates the native file for every coding agent from the
	// .hatch/ source, so the rule must be present everywhere it lands.
	generated := []string{
		"CLAUDE.md",
		"AGENTS.md",
		".rules",
		".github/copilot-instructions.md",
		".cursor/rules/005-issue-and-pr-suffix.mdc",
	}
	for _, name := range generated {
		content := readFile(t, name)
		if !strings.Contains(content, heading) {
			t.Fatalf("%s missing rule heading %q", name, heading)
		}
		if !strings.Contains(content, marker) {
			t.Fatalf("%s missing suffix marker %q", name, marker)
		}
	}
}
