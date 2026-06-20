// Test overview:
//
// System under test: tracked Go test files and their top-of-file technical overview comments.
// These tests exercise repository-wide enforcement that every visible test file starts with a structured overview before package declaration.
// The suite protects future test files from losing the system-under-test context required by issue #216.

package a3_test

import (
	"os/exec"
	"strings"
	"testing"
)

func TestTestFilesStartWithOverview(t *testing.T) {
	for _, file := range trackedTestFiles(t) {
		t.Run(file, func(t *testing.T) {
			content := readFile(t, file)

			if !strings.HasPrefix(content, "// Test overview:\n") {
				t.Fatalf("%s must start with // Test overview:", file)
			}

			packageStart := strings.Index(content, "\npackage ")
			if packageStart < 0 {
				t.Fatalf("%s missing package declaration", file)
			}

			overview := content[:packageStart]
			if !strings.Contains(overview, "\n// System under test: ") {
				t.Fatalf("%s overview must include System under test:", file)
			}
			if !strings.HasSuffix(overview, "\n") {
				t.Fatalf("%s overview must leave a blank line before package", file)
			}
		})
	}
}

func trackedTestFiles(t *testing.T) []string {
	t.Helper()

	cmd := exec.Command("git", "ls-files", "-z", "--", "*_test.go")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("list tracked test files: %v\n%s", err, out)
	}

	raw := strings.TrimSuffix(string(out), "\x00")
	if raw == "" {
		t.Fatal("no tracked test files")
	}
	return strings.Split(raw, "\x00")
}
