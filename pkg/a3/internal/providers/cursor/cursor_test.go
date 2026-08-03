// Test overview:
//
// System under test: Cursor Agent CLI command construction.
// These tests protect a3-managed headless transport flags from provider-native overrides.

package cursor

import (
	"strings"
	"testing"

	"github.com/grafana/a3/pkg/a3/internal/providers"
)

func TestBuildRejectsManagedTransportArgs(t *testing.T) {
	t.Parallel()
	for _, arg := range []string{"-p", "--print", "-f", "--force", "--output-format=json", "--stream-partial-output", "--resume"} {
		_, err := Build(providers.Request{ExtraArgs: []string{arg}})
		if err == nil || !strings.Contains(err.Error(), "managed by a3") {
			t.Fatalf("arg %q: error = %v, want managed argument error", arg, err)
		}
	}
}
