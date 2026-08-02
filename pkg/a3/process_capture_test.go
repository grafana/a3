// Test overview:
//
// System under test: managed stdout capture and its effect on Process.Wait.
// These tests exercise the app-server JSONL size floor, scanner overflow, and
// underlying reader failures. The suite protects callers from truncated output
// being reported as a successful agent run.

package a3

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/grafana/a3/pkg/proc"
)

const requiredJSONLineBytes = 16 * 1024 * 1024

func TestProcessCaptureAcceptsSixteenMiBJSONLine(t *testing.T) {
	prefix := `{"method":"item/agentMessage/delta","params":{"itemId":"message-1","delta":"`
	suffix := `"}}`
	payload := strings.Repeat("x", requiredJSONLineBytes-len(prefix)-len(suffix))
	line := prefix + payload + suffix
	if len(line) != requiredJSONLineBytes {
		t.Fatalf("test JSON line = %d bytes, want %d", len(line), requiredJSONLineBytes)
	}

	client, cleanup := NewClient(
		withProcessRunner(&captureRunner{stdout: strings.NewReader(line + "\n")}),
		WithStateDir(t.TempDir()),
	)
	defer cleanup()

	process, err := client.EnqueueCommand(context.Background(), Request{Provider: ProviderCodex}, CommandSpec{Path: "codex", Args: []string{"app-server"}})
	if err != nil {
		t.Fatal(err)
	}
	result, err := process.Wait(context.Background())
	if err != nil {
		t.Fatalf("Wait returned capture error for 16 MiB JSON line: %v", err)
	}
	if len(result.Output) != len(line)+1 {
		t.Fatalf("captured output = %d bytes, want %d", len(result.Output), len(line)+1)
	}
	if result.Message != payload {
		t.Fatalf("parsed message = %d bytes, want %d", len(result.Message), len(payload))
	}
}

func TestProcessWaitReturnsScannerOverflow(t *testing.T) {
	stdout := strings.NewReader(strings.Repeat("x", requiredJSONLineBytes+1) + "\n")
	client, cleanup := NewClient(
		withProcessRunner(&captureRunner{stdout: stdout}),
		WithStateDir(t.TempDir()),
	)
	defer cleanup()

	process, err := client.EnqueueCommand(context.Background(), Request{Provider: ProviderCodex}, CommandSpec{Path: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = process.Wait(context.Background())
	if err == nil || !strings.Contains(err.Error(), "token too long") {
		t.Fatalf("Wait error = %v, want scanner token-too-long error", err)
	}
}

func TestProcessWaitReturnsStdoutReadError(t *testing.T) {
	wantErr := errors.New("read stdout failed")
	stdout := io.MultiReader(strings.NewReader("partial output\n"), failingReader{err: wantErr})
	client, cleanup := NewClient(
		withProcessRunner(&captureRunner{stdout: stdout}),
		WithStateDir(t.TempDir()),
	)
	defer cleanup()

	process, err := client.EnqueueCommand(context.Background(), Request{Provider: ProviderTestEcho}, CommandSpec{Path: "reader"})
	if err != nil {
		t.Fatal(err)
	}
	result, err := process.Wait(context.Background())
	if !errors.Is(err, wantErr) {
		t.Fatalf("Wait error = %v, want wrapped read error %v", err, wantErr)
	}
	if result.Output != "partial output\n" {
		t.Fatalf("partial Output = %q", result.Output)
	}
}

type captureRunner struct {
	stdout io.Reader
}

func (r *captureRunner) StartProcess(context.Context, CommandSpec) (proc.Process, error) {
	return &captureProcess{
		stdin:  discardWriteCloser{Writer: io.Discard},
		stdout: r.stdout,
		stderr: strings.NewReader(""),
	}, nil
}

type captureProcess struct {
	stdin  io.WriteCloser
	stdout io.Reader
	stderr io.Reader
}

func (p *captureProcess) PID() int               { return 1234 }
func (p *captureProcess) PGID() int              { return 1234 }
func (p *captureProcess) Stdin() io.WriteCloser  { return p.stdin }
func (p *captureProcess) Stdout() io.Reader      { return p.stdout }
func (p *captureProcess) Stderr() io.Reader      { return p.stderr }
func (p *captureProcess) Wait() error            { return nil }
func (p *captureProcess) Signal(os.Signal) error { return nil }
func (p *captureProcess) Kill() error            { return nil }

type discardWriteCloser struct {
	io.Writer
}

func (discardWriteCloser) Close() error { return nil }

type failingReader struct {
	err error
}

func (r failingReader) Read([]byte) (int, error) {
	return 0, r.err
}
