// Test overview:
//
// System under test: the Hatch-authored GitHub rules and their generated outputs.
// These tests exercise issue and pull request attribution, pull request lifecycle guidance, and marker spelling.
// The suite protects generated agent instructions from inconsistent GitHub requirements.

package a3_test

import (
	"regexp"
	"strings"
	"testing"
)

// The project keeps a single source of truth for agent guidance under
// .hatch/ and generates native files for every coding agent. A new rule
// must instruct agents to use only truthful attribution. The Claude marker is
// valid for Claude-produced work, but must never be assigned to another agent.
func TestHatchRuleRequiresTruthfulIssueAndPRAttribution(t *testing.T) {
	const (
		heading     = "# 005 Issue and PR Attribution"
		marker      = "<a3:claude>"
	)

	source := readFile(t, ".hatch/_rules/005-issue-and-pr-suffix.md")
	for _, want := range []string{
		heading,
		marker,
		"truthfully identifies",
		"produced by Claude",
		"omit attribution",
		"issue",
		"pull request",
		"comment",
	} {
		if !strings.Contains(source, want) {
			t.Fatalf("hatch rule source missing %q", want)
		}
	}

	// In comments the marker must come first so the agent attribution is
	// visible up front, rather than being appended at the end.
	if !strings.Contains(source, "begin the\ncomment") {
		t.Fatalf("hatch rule source must instruct beginning comments with the marker")
	}
	if strings.Contains(source, "end the\ncomment") {
		t.Fatalf("hatch rule source must not instruct ending comments with the marker")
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
			t.Fatalf("%s missing protected marker %q", name, marker)
		}
		for _, want := range []string{"truthfully identifies", "produced by Claude", "omit attribution"} {
			if !strings.Contains(content, want) {
				t.Fatalf("%s missing attribution guidance %q", name, want)
			}
		}
	}
}

// Agents tend to open follow-up issues for every minor observation they make
// while implementing, which floods the tracker. The GitHub Issues rule must
// tell agents to hold back follow-up issues unless they are very important, and
// that guidance must reach every generated agent file.
func TestHatchRuleDiscouragesUnimportantFollowUpIssues(t *testing.T) {
	const heading = "# 004 GitHub Issues"

	source := readFile(t, ".hatch/_rules/004-github-issues.md")
	for _, want := range []string{"follow-up issues", "very important"} {
		if !strings.Contains(source, want) {
			t.Fatalf("hatch rule source missing %q", want)
		}
	}

	generated := []string{
		"CLAUDE.md",
		"AGENTS.md",
		".rules",
		".github/copilot-instructions.md",
		".cursor/rules/004-github-issues.mdc",
	}
	for _, name := range generated {
		content := readFile(t, name)
		if !strings.Contains(content, heading) {
			t.Fatalf("%s missing rule heading %q", name, heading)
		}
		for _, want := range []string{"follow-up issues", "very important"} {
			if !strings.Contains(content, want) {
				t.Fatalf("%s missing follow-up issue guidance %q", name, want)
			}
		}
	}
}

func TestHatchRuleMovesFinishedPullRequestsOutOfDraft(t *testing.T) {
	const heading = "# 006 Pull Request Lifecycle"

	required := []string{
		"only while work is still in progress",
		"ready to merge",
		"ready for review",
		"Do not leave completed",
	}
	source := readFile(t, ".hatch/_rules/006-pull-request-lifecycle.md")
	for _, want := range required {
		if !strings.Contains(source, want) {
			t.Fatalf("hatch rule source missing %q", want)
		}
	}

	generated := []string{
		"CLAUDE.md",
		"AGENTS.md",
		".rules",
		".github/copilot-instructions.md",
		".cursor/rules/006-pull-request-lifecycle.mdc",
	}
	for _, name := range generated {
		content := readFile(t, name)
		if !strings.Contains(content, heading) {
			t.Fatalf("%s missing rule heading %q", name, heading)
		}
		for _, want := range required {
			if !strings.Contains(content, want) {
				t.Fatalf("%s missing pull request lifecycle guidance %q", name, want)
			}
		}
	}
}

func TestAgentMarkerAlwaysUsesAngleBrackets(t *testing.T) {
	bareMarker := regexp.MustCompile(`(^|[^<])a3:claude([^>]|$)`)
	files := []string{
		".hatch/_rules/005-issue-and-pr-suffix.md",
		"CLAUDE.md",
		"AGENTS.md",
		".rules",
		".github/copilot-instructions.md",
		".cursor/rules/005-issue-and-pr-suffix.mdc",
		".github/workflows/agent.yml",
		"README.md",
	}

	for _, file := range files {
		content := readFile(t, file)
		if match := bareMarker.FindString(content); match != "" {
			t.Fatalf("%s contains bare agent marker %q; use <a3:claude>", file, strings.TrimSpace(match))
		}
	}
}

func TestAutodevSkillUsesExistingReviewExamplePath(t *testing.T) {
	const path = "pkg/a3/process_lifecycle.go"
	for _, file := range []string{
		".hatch/_skills/autodev/SKILL.md",
		".agents/skills/autodev/SKILL.md",
		".claude/skills/autodev/SKILL.md",
		".opencode/skills/autodev/SKILL.md",
		".cursor/rules/skill-autodev.mdc",
		".github/copilot-instructions.md",
		".rules",
	} {
		content := readFile(t, file)
		if strings.Contains(content, "pkg/a3/run.go") {
			t.Fatalf("%s references removed pkg/a3/run.go", file)
		}
		if !strings.Contains(content, path) {
			t.Fatalf("%s missing existing review example path %s", file, path)
		}
	}
}
