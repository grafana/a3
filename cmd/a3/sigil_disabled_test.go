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
