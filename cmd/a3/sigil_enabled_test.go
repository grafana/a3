//go:build a3sigil

package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestCLIAllowsSigilWhenBuiltWithTag(t *testing.T) {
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
				Enabled:  true,
				Protocol: "none",
			},
		},
	)
	if code != 0 {
		t.Fatalf("code = %d, stderr = %q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "RUN ID\tPROVIDER") {
		t.Fatalf("stdout = %q", stdout.String())
	}
	if stderr.String() != "" {
		t.Fatalf("stderr = %q", stderr.String())
	}
}
