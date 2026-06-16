package exp_a3_test

import (
	"os"
	"strings"
	"testing"
)

func TestReadmeShowsCLIUsageBeforeGoAPIExamples(t *testing.T) {
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatalf("read README: %v", err)
	}

	content := string(readme)
	cliUsage := indexOrFatal(t, content, "a3 ask --provider")
	goAPIExample := indexOrFatal(t, content, "client.Start(ctx, a3.Request")

	if cliUsage > goAPIExample {
		t.Fatalf("README should show CLI usage before Go API examples")
	}
}

func indexOrFatal(t *testing.T, content, want string) int {
	t.Helper()

	index := strings.Index(content, want)
	if index < 0 {
		t.Fatalf("README missing %q", want)
	}
	return index
}
