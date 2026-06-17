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

func TestReadmeLinksToGitHubPagesDocumentation(t *testing.T) {
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatalf("read README: %v", err)
	}

	content := string(readme)
	required := []string{
		"https://fuzzy-carnival-p3vw26j.pages.github.io/",
		"docs/",
		"GitHub Pages",
	}

	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("README missing documentation link %q", want)
		}
	}
}

func TestDocsIndexCoversProjectGuide(t *testing.T) {
	doc, err := os.ReadFile("docs/index.md")
	if err != nil {
		t.Fatalf("read docs index: %v", err)
	}

	content := string(doc)
	required := []string{
		"Install",
		"CLI usage",
		"Providers",
		"API and lifecycle",
		"State and process management",
		"Development and testing",
	}

	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("docs index missing %q", want)
		}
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
