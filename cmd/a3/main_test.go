package main

import (
	"bytes"
	"context"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/grafana/exp-a3/pkg/a3"
)

func TestCLIAskTestEcho(t *testing.T) {
	bin := buildTestEcho(t)
	t.Setenv("A3_TESTECHO_BIN", bin)
	t.Setenv("A3_STATE_DIR", t.TempDir())
	var stdout, stderr bytes.Buffer
	code := run([]string{"ask", "--provider", "testecho", "hello"}, &stdout, &stderr, strings.NewReader(""))
	if code != 0 {
		t.Fatalf("code = %d, stderr = %q", code, stderr.String())
	}
	if stdout.String() != "echo: hello\n" {
		t.Fatalf("stdout = %q", stdout.String())
	}
}

func TestCLIAskErrorExit(t *testing.T) {
	bin := buildTestEcho(t)
	t.Setenv("A3_TESTECHO_BIN", bin)
	t.Setenv("A3_STATE_DIR", t.TempDir())
	var stdout, stderr bytes.Buffer
	code := run([]string{"ask", "--provider", "testecho", "--testecho-mode", "error", "hello"}, &stdout, &stderr, strings.NewReader(""))
	if code != 7 {
		t.Fatalf("code = %d, stdout = %q stderr = %q", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), "testecho error") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestCLIPSListsState(t *testing.T) {
	bin := buildTestEcho(t)
	t.Setenv("A3_TESTECHO_BIN", bin)
	t.Setenv("A3_STATE_DIR", t.TempDir())
	var stdout, stderr bytes.Buffer
	code := run([]string{"ask", "--provider", "testecho", "hello"}, &stdout, &stderr, strings.NewReader(""))
	if code != 0 {
		t.Fatalf("ask code = %d, stderr = %q", code, stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	code = run([]string{"ps"}, &stdout, &stderr, strings.NewReader(""))
	if code != 0 {
		t.Fatalf("ps code = %d, stderr = %q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "testecho") || !strings.Contains(stdout.String(), "exited") {
		t.Fatalf("ps stdout = %q", stdout.String())
	}
}

func TestCLIKillKnownRun(t *testing.T) {
	bin := buildTestEcho(t)
	stateDir := t.TempDir()
	t.Setenv("A3_TESTECHO_BIN", bin)
	t.Setenv("A3_STATE_DIR", stateDir)

	client := a3.NewClient(a3.WithStateDir(stateDir))
	run, err := client.Start(t.Context(), a3.Request{Provider: a3.ProviderTestEcho, TestEchoMode: "hang"})
	if err != nil {
		t.Fatal(err)
	}
	waitForCLIOutput(t, run.Events(), "ready")

	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"kill", run.ID()}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("code = %d, stderr = %q", code, stderr.String())
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err := run.Wait(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestCLIFlagParsing(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"ask", "--provider", "testecho"}, &stdout, &stderr, strings.NewReader(""))
	if code != 2 {
		t.Fatalf("code = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "requires exactly one prompt") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func runCLI(args []string, stdout, stderr *bytes.Buffer) int {
	return run(args, stdout, stderr, strings.NewReader(""))
}

func waitForCLIOutput(t *testing.T, events <-chan a3.Event, line string) {
	t.Helper()
	timeout := time.After(time.Second)
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				t.Fatalf("events closed before %q", line)
			}
			if ev.Type == a3.EventStdout && ev.Data == line {
				return
			}
		case <-timeout:
			t.Fatalf("timed out waiting for %q", line)
		}
	}
}

func buildTestEcho(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
	bin := filepath.Join(t.TempDir(), "a3-testecho")
	cmd := exec.Command("go", "build", "-o", bin, "./cmd/a3-testecho")
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build testecho: %v\n%s", err, out)
	}
	return bin
}
