// Test overview:
//
// System under test: Grafana Agent Observability command instrumentation.
// These tests protect launcher argv ordering, command metadata preservation,
// configuration snapshots, and Grafana-specific validation.

package grafana

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/grafana/a3/pkg/proc"
)

func TestInstrumentWrapsCommandWithAgentObservabilityLauncher(t *testing.T) {
	t.Parallel()

	tags := []string{"project=a3", "team=ai"}
	instrumenter := New(Config{Agent: "claude", Tags: tags})
	tags[0] = "mutated=true"

	got, err := instrumenter.Instrument(context.Background(), proc.Command{
		Path:    "/opt/bin/claude",
		Args:    []string{"-p", "hello"},
		Env:     []string{"AGENTO11Y_ENDPOINT=x"},
		Workdir: "/workspace",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := proc.Command{
		Path:    "agento11y",
		Args:    []string{"claude", "--tag", "project=a3", "--tag", "team=ai", "--", "-p", "hello"},
		Env:     []string{"AGENTO11Y_ENDPOINT=x"},
		Workdir: "/workspace",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Instrument() = %#v, want %#v", got, want)
	}
}

func TestInstrumentUsesConfiguredLauncher(t *testing.T) {
	t.Parallel()

	instrumenter := New(Config{Agent: "codex", Launcher: "/opt/bin/agento11y"})
	got, err := instrumenter.Instrument(context.Background(), proc.Command{Path: "codex", Args: []string{"app-server", "--stdio"}})
	if err != nil {
		t.Fatal(err)
	}
	if got.Path != "/opt/bin/agento11y" {
		t.Fatalf("Path = %q, want configured launcher", got.Path)
	}
	if want := []string{"codex", "--", "app-server", "--stdio"}; !reflect.DeepEqual(got.Args, want) {
		t.Fatalf("Args = %#v, want %#v", got.Args, want)
	}
}

func TestInstrumentUsesA3LauncherEnvironmentOverride(t *testing.T) {
	t.Setenv("A3_O11Y_BIN", "/env/bin/agento11y")

	instrumenter := New(Config{Agent: "opencode"})
	got, err := instrumenter.Instrument(context.Background(), proc.Command{Path: "opencode"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Path != "/env/bin/agento11y" {
		t.Fatalf("Path = %q, want environment override", got.Path)
	}
}

func TestInstrumentRejectsUnsupportedAgent(t *testing.T) {
	t.Parallel()

	for _, agent := range []string{"", "gemini", "qwen", "testecho"} {
		instrumenter := New(Config{Agent: agent})
		_, err := instrumenter.Instrument(context.Background(), proc.Command{Path: agent})
		if !errors.Is(err, ErrUnsupportedAgent) {
			t.Fatalf("agent %q: error = %v, want ErrUnsupportedAgent", agent, err)
		}
	}
}

func TestInstrumentRejectsInvalidTag(t *testing.T) {
	t.Parallel()

	for _, tag := range []string{"noequals", "=novalue"} {
		instrumenter := New(Config{Agent: "pi", Tags: []string{tag}})
		_, err := instrumenter.Instrument(context.Background(), proc.Command{Path: "pi"})
		if !errors.Is(err, ErrInvalidTag) {
			t.Fatalf("tag %q: error = %v, want ErrInvalidTag", tag, err)
		}
	}
}
