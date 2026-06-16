package exp_a3_test

import (
	"os"
	"strings"
	"testing"
)

func TestGoStyleRuleMentionsMatRyerPatterns(t *testing.T) {
	rule, err := os.ReadFile(".hatch/_rules/003-go-style.md")
	if err != nil {
		t.Fatalf("read Go style hatch rule: %v", err)
	}

	content := string(rule)
	required := []string{
		"Mat Ryer",
		"line-of-sight",
		"small focused functions",
		"table-driven tests",
		"tiny interfaces",
		"clear errors",
		"avoid needless abstraction",
	}

	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("Go style rule missing %q", want)
		}
	}
}
