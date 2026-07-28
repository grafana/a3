// Test overview:
//
// System under test: the repository Renovate configuration.
// The suite prevents Renovate from proposing root repository tags for the
// retired nested Sigil Go module path, because those tags cannot be resolved
// as Go module versions.

package a3_test

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

func TestRenovateIgnoresRetiredSigilModule(t *testing.T) {
	data, err := os.ReadFile("renovate.json")
	if err != nil {
		t.Fatalf("read Renovate config: %v", err)
	}

	var config struct {
		IgnoreDeps []string `json:"ignoreDeps"`
	}
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatalf("parse Renovate config: %v", err)
	}

	const module = "github.com/grafana/sigil/sdks/go"
	if !slices.Contains(config.IgnoreDeps, module) {
		t.Fatalf("Renovate ignoreDeps missing retired module %q", module)
	}
}
