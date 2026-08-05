// Test overview:
//
// System under test: request-scoped process instrumentation.
// These tests exercise provider-built and exact commands, command snapshots,
// and instrumentation failures before process launch.

package a3

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/grafana/a3/pkg/proc"
)

func TestStartInstrumentsProviderCommandBeforeLaunch(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	instrumenter := &recordingInstrumenter{
		command: proc.Command{
			Path:    "instrumented",
			Args:    []string{"--", "original"},
			Env:     []string{"INSTRUMENTED=true"},
			Workdir: "/instrumented/workdir",
		},
	}
	client, cleanup := newTestClient(withProcessRunner(fake), WithStateDir(t.TempDir()))
	defer cleanup()

	process, err := client.Start(context.Background(), Request{
		Provider:     TestEcho,
		CommandPath:  "original",
		ExtraArgs:    []string{"one", "two"},
		Env:          []string{"ORIGINAL=true"},
		Workdir:      "/original/workdir",
		Instrumenter: instrumenter,
	})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)

	wantOriginal := proc.Command{
		Path:    "original",
		Args:    []string{"one", "two"},
		Env:     []string{"ORIGINAL=true"},
		Workdir: "/original/workdir",
	}
	if !reflect.DeepEqual(instrumenter.got, wantOriginal) {
		t.Fatalf("instrumented command = %#v, want %#v", instrumenter.got, wantOriginal)
	}
	wantStarted := CommandSpec{
		Path:    "instrumented",
		Args:    []string{"--", "original"},
		Env:     []string{"INSTRUMENTED=true"},
		Workdir: "/instrumented/workdir",
	}
	if !reflect.DeepEqual(subprocess.spec, wantStarted) {
		t.Fatalf("started command = %#v, want %#v", subprocess.spec, wantStarted)
	}

	subprocess.finish(nil)
	if _, err := process.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestStartCommandAppliesInstrumentationToExactCommand(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	instrumenter := &recordingInstrumenter{
		command: proc.Command{Path: "launcher", Args: []string{"--", "exact"}},
	}
	client, cleanup := newTestClient(withProcessRunner(fake), WithStateDir(t.TempDir()))
	defer cleanup()

	process, err := client.StartCommand(context.Background(), Request{
		Provider:     Codex,
		Instrumenter: instrumenter,
	}, CommandSpec{Path: "exact", Args: []string{"app-server"}})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	if subprocess.spec.Path != "launcher" || !reflect.DeepEqual(subprocess.spec.Args, []string{"--", "exact"}) {
		t.Fatalf("started command = %#v, want instrumented exact command", subprocess.spec)
	}

	subprocess.finish(nil)
	if _, err := process.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestStartReturnsInstrumentationFailureWithoutLaunching(t *testing.T) {
	t.Parallel()

	wantErr := errors.New("instrumentation failed")
	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake), WithStateDir(t.TempDir()))
	defer cleanup()

	_, err := client.Start(context.Background(), Request{
		Provider:     TestEcho,
		Instrumenter: &recordingInstrumenter{err: wantErr},
	})
	if !errors.Is(err, wantErr) {
		t.Fatalf("Start error = %v, want %v", err, wantErr)
	}
	if got := fake.processCount(); got != 0 {
		t.Fatalf("started processes = %d, want 0", got)
	}
}

type recordingInstrumenter struct {
	got     proc.Command
	command proc.Command
	err     error
}

func (i *recordingInstrumenter) Instrument(_ context.Context, command proc.Command) (proc.Command, error) {
	i.got = command
	if i.err != nil {
		return proc.Command{}, i.err
	}
	return i.command, nil
}
