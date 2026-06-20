// Test overview:
//
// System under test: the sigil instrumentation implementation plan under plans/.
// These tests exercise the plan's required package touchpoints, lifecycle concepts, provider coverage, redaction notes, and TDD guidance.
// The suite protects architectural planning detail that future implementation work relies on.

package a3_test

import (
	"strings"
	"testing"
)

func TestSigilInstrumentationPlanCoversIntegrationShape(t *testing.T) {
	content := readFile(t, "plans/sigil-instrumentation.md")

	required := []string{
		"Issue #177",
		"pkg/a3/types.go",
		"pkg/a3/run.go",
		"pkg/cesslog/cesslog.go",
		"cmd/a3/render.go",
		"RunHandler",
		"WithRunHandler",
		"MultiHandler",
		"deliberately avoids \"observer\" vocabulary",
		"a3sigil",
		"StartGeneration",
		"StartStreamingGeneration",
		"SetResult",
		"SetCallError",
		"Shutdown",
		"non-fatal",
		"ConversationID",
		"OutputLogPaths",
		"Claude stream-json",
		"opencode",
		"redaction",
		"TDD",
	}
	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("sigil instrumentation plan missing %q", want)
		}
	}
}
