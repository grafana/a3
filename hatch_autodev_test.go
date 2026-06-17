package a3_test

import (
	"os"
	"strings"
	"testing"
)

func TestAutodevSkillSleepsAndChecksAgainWhenFinished(t *testing.T) {
	skill, err := os.ReadFile(".hatch/_skills/autodev/SKILL.md")
	if err != nil {
		t.Fatalf("read autodev skill source: %v", err)
	}

	content := string(skill)
	required := []string{
		"sleep before checking for new work again",
		"repeat the discovery flow",
		"Babysit all open PRs",
		"Merge ready PRs",
		"Comment on issues that are asking a question",
		"do not start a branch or open a PR",
		"watch for replies",
		"Stop watching issues that get closed",
		"check for new items between working on others",
		"Keep work in subagents",
		"Do not exit simply because the current PR is ready",
		"gh issue list --state open --limit 100",
		"Use all open issues as the authoritative work queue",
		"Do not require a discovery label",
		"Post progress comments at meaningful milestones",
		"worktree created",
		"tests pass",
		"PR is open",
	}

	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("autodev skill missing %q", want)
		}
	}

	forbidden := []string{
		"gh issue list --state open --label AGENT",
		"Use open issues with the `AGENT` label",
		"Ignore open issues without the `AGENT`",
		"gh project",
		"GitHub Projects",
		"project board",
		"project boards",
	}
	for _, unwanted := range forbidden {
		if strings.Contains(content, unwanted) {
			t.Fatalf("autodev skill still mentions %q", unwanted)
		}
	}
}
