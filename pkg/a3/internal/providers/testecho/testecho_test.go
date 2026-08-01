// Test overview:
//
// System under test: deterministic testecho provider command builder.
// These tests exercise explicit mode, default mode, and extra argument mapping.
// The suite protects local test process startup from regressions.

package testecho

import (
	"reflect"
	"testing"

	"github.com/grafana/a3/pkg/a3/internal/providers"
)

func TestBuildAddsModeAndExtraArgs(t *testing.T) {
	t.Parallel()

	spec, err := Build(providers.Request{
		CommandPath:  "a3-testecho",
		TestEchoMode: "slow",
		ExtraArgs:    []string{"x"},
	})
	if err != nil {
		t.Fatal(err)
	}

	wantArgs := []string{"slow", "x"}
	if spec.Path != "a3-testecho" || !reflect.DeepEqual(spec.Args, wantArgs) {
		t.Fatalf("got %q %#v, want a3-testecho %#v", spec.Path, spec.Args, wantArgs)
	}
}

func TestBuildDefaultsToEchoMode(t *testing.T) {
	t.Parallel()

	spec, err := Build(providers.Request{CommandPath: "a3-testecho"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(spec.Args, []string{"echo"}) {
		t.Fatalf("Args = %#v, want echo mode", spec.Args)
	}
}
