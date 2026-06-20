// Test overview:
//
// System under test: untagged a3 CLI behavior when Sigil runtime export is explicitly enabled.
// These tests exercise the unsupported-build error path for ordinary builds without the a3sigil tag.
// The suite protects default CLI builds from accidentally importing or silently ignoring Sigil runtime configuration.

//go:build !a3sigil

package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestCLIRejectsSigilWhenBuiltWithoutTag(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer
	code := runWithConfig(
		[]string{"ps"},
		&stdout,
		&stderr,
		strings.NewReader(""),
		runConfig{
			stateDir: t.TempDir(),
			sigil: sigilRuntimeConfig{
				Enabled: true,
			},
		},
	)
	if code != 2 {
		t.Fatalf("code = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "a3 was built without Sigil support; rebuild with -tags a3sigil") {
		t.Fatalf("stderr = %q", stderr.String())
	}
	if stdout.String() != "" {
		t.Fatalf("stdout = %q", stdout.String())
	}
}
