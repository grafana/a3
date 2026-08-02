// Test overview:
//
// System under test: Gemini provider command builder.
// These tests exercise prompt and extra argument mapping.
// The suite protects provider-specific CLI arguments from regressions.

package gemini

import (
	"reflect"
	"testing"

	"github.com/grafana/a3/pkg/a3/internal/providers"
)

func TestBuildAddsPromptAndExtraArgs(t *testing.T) {
	t.Parallel()

	spec, err := Build(providers.Request{
		CommandPath: "gemini",
		Prompt:      "hello",
		ExtraArgs:   []string{"--model", "gemini-2.5-pro", "--yolo"},
	})
	if err != nil {
		t.Fatal(err)
	}

	wantArgs := []string{"--prompt", "hello", "--output-format", "stream-json", "--model", "gemini-2.5-pro", "--yolo"}
	if spec.Path != "gemini" || !reflect.DeepEqual(spec.Args, wantArgs) {
		t.Fatalf("got %q %#v, want gemini %#v", spec.Path, spec.Args, wantArgs)
	}
}
