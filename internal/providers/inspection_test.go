package providers

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInspectExecutableResolvesRelativeCommandAndVersion(t *testing.T) {
	t.Parallel()

	workdir := t.TempDir()
	command := filepath.Join("bin", "agent")
	path := filepath.Join(workdir, command)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\nprintf 'agent v1.2.3\\n'\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	got, err := InspectExecutable(context.Background(), command, workdir, []string{"TEST_INSPECTION=1"})
	if err != nil {
		t.Fatal(err)
	}
	wantPath, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Command != command || got.Path != wantPath || got.Version != "1.2.3" {
		t.Fatalf("inspection = %#v, want command %q path %q version 1.2.3", got, command, wantPath)
	}
	if len(got.Diagnostics) != 0 {
		t.Fatalf("diagnostics = %#v, want none", got.Diagnostics)
	}
}

func TestInspectExecutableReportsVersionDiagnosticAndHardFailures(t *testing.T) {
	t.Parallel()

	workdir := t.TempDir()
	path := filepath.Join(workdir, "agent")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nprintf 'development build\\n'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := InspectExecutable(context.Background(), path, workdir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != "" || len(got.Diagnostics) != 1 || !strings.Contains(got.Diagnostics[0].Message, "unrecognized") {
		t.Fatalf("inspection = %#v, want version diagnostic", got)
	}

	_, err = InspectExecutable(context.Background(), filepath.Join(workdir, "missing"), workdir, nil)
	if err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("missing executable error = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = InspectExecutable(ctx, path, workdir, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled error = %v, want context.Canceled", err)
	}
}
