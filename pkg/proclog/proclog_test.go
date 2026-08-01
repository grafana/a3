// Test overview:
//
// System under test: proclog capture and runner middleware for process IO logging.
// These tests exercise timestamped log files, safe filename generation, context cancellation, stream passthrough, and raw-log-only output.
// The suite protects process log capture as an additive behavior that does not interfere with live streams.

package proclog

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/grafana/a3/pkg/proc"
)

func TestCaptureWritesReaderToTimestampedLog(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	rec := Recorder{
		Dir: dir,
		Now: func() time.Time {
			return time.Date(2026, 6, 17, 20, 30, 40, 0, time.UTC)
		},
	}

	path, done, err := rec.Capture(context.Background(), Metadata{
		Provider: "claude",
		ID:       "run_123",
		PID:      1234,
		PGID:     5678,
		Stream:   "stdout",
	}, strings.NewReader("hello\nworld\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	if filepath.Dir(path) != dir {
		t.Fatalf("dir = %q, want %q", filepath.Dir(path), dir)
	}
	if got, want := filepath.Base(path), "20260617T203040Z-claude-run_123-pid1234-pgid5678-stdout.log"; got != want {
		t.Fatalf("base = %q, want %q", got, want)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("mode = %v, want 0600", got)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "hello\nworld\n" {
		t.Fatalf("data = %q", data)
	}
}

func TestCaptureSanitizesUnsafeFilenameComponents(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	rec := Recorder{
		Dir: dir,
		Now: func() time.Time {
			return time.Date(2026, 6, 17, 20, 30, 40, 0, time.UTC)
		},
	}

	path, done, err := rec.Capture(context.Background(), Metadata{
		Provider: "../gh cli",
		ID:       "process/id?",
		PID:      99,
		PGID:     100,
		Stream:   "std/err",
	}, strings.NewReader("safe\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	if got, want := filepath.Base(path), "20260617T203040Z-..-gh-cli-process-id-pid99-pgid100-std-err.log"; got != want {
		t.Fatalf("base = %q, want %q", got, want)
	}
}

func TestCaptureStopsWhenContextIsCanceled(t *testing.T) {
	t.Parallel()

	pr, pw := io.Pipe()
	rec := Recorder{Dir: t.TempDir()}
	ctx, cancel := context.WithCancel(context.Background())
	path, done, err := rec.Capture(ctx, Metadata{Provider: "codex", PID: 42, Stream: "stderr"}, pr)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := pw.Write([]byte("before\n")); err != nil {
		t.Fatal(err)
	}
	cancel()

	err = <-done
	if err == nil {
		t.Fatal("err = nil, want cancellation")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context canceled", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "before\n" {
		t.Fatalf("data = %q", data)
	}
	_ = pw.Close()
}

func TestRunnerMiddlewarePassesThroughStreamsAndLogsThem(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	process := &fakeProcess{
		stdout: io.NopCloser(strings.NewReader("out\n")),
		stderr: io.NopCloser(strings.NewReader("err\n")),
	}
	runner := Wrap(proc.RunnerFunc(func(context.Context, proc.Command) (proc.Process, error) {
		return process, nil
	}), Recorder{Dir: dir})

	got, err := runner.Start(context.Background(), proc.Command{Path: "testecho"})
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := io.ReadAll(got.Stdout())
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := io.ReadAll(got.Stderr())
	if err != nil {
		t.Fatal(err)
	}
	if string(stdout) != "out\n" || string(stderr) != "err\n" {
		t.Fatalf("stdout=%q stderr=%q", stdout, stderr)
	}
	if err := got.Wait(); err != nil {
		t.Fatal(err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Raw stdout + raw stderr logs only.
	if len(entries) != 2 {
		t.Fatalf("len(entries) = %d, want 2", len(entries))
	}
	contents := map[string]string{}
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		contents[entry.Name()] = string(data)
	}
	if !hasLog(contents, "stdout.log", "out\n") || !hasLog(contents, "stderr.log", "err\n") {
		t.Fatalf("logs = %#v", contents)
	}
}

func TestCaptureWritesRawLogOnlyNoSummary(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	rec := Recorder{
		Dir: dir,
		Now: func() time.Time {
			return time.Date(2026, 6, 17, 20, 30, 40, 0, time.UTC)
		},
	}

	stream := `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"hi there"}]}}` + "\n" +
		`{"type":"stream_event","event":{"type":"content_block_delta"}}` + "\n"

	pr, pw := io.Pipe()
	path, done, err := rec.captureToWriter(context.Background(), Metadata{
		Provider: "claude",
		ID:       "run_1",
		PID:      1,
		PGID:     2,
		Stream:   "stdout",
	}, strings.NewReader(stream), pw)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = io.Copy(io.Discard, pr) }()
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != stream {
		t.Fatalf("raw log changed: %q", raw)
	}

	// No separate summary file is created (removed; the compact view is now
	// rendered on stdout by the CLI instead).
	summaryPath := strings.TrimSuffix(path, ".log") + ".summary.log"
	if _, err := os.Stat(summaryPath); !os.IsNotExist(err) {
		t.Fatalf("summary file should not exist, stat err = %v", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("len(entries) = %d, want 1 (raw log only)", len(entries))
	}
}

func hasLog(logs map[string]string, stream, data string) bool {
	for name, got := range logs {
		if strings.Contains(name, stream) && got == data {
			return true
		}
	}
	return false
}

type fakeProcess struct {
	stdout io.Reader
	stderr io.Reader
}

func (p *fakeProcess) PID() int                    { return 42 }
func (p *fakeProcess) PGID() int                   { return 43 }
func (p *fakeProcess) Stdin() io.WriteCloser       { return nopWriteCloser{} }
func (p *fakeProcess) Stdout() io.Reader           { return p.stdout }
func (p *fakeProcess) Stderr() io.Reader           { return p.stderr }
func (p *fakeProcess) Wait() error                 { return nil }
func (p *fakeProcess) Signal(os.Signal) error      { return nil }
func (p *fakeProcess) Kill() error                 { return nil }
func (p *fakeProcess) setStdout(r io.Reader)       { p.stdout = r }
func (p *fakeProcess) setStderr(r io.Reader)       { p.stderr = r }
func (p *fakeProcess) stdoutReader() io.ReadCloser { return p.stdout.(io.ReadCloser) }
func (p *fakeProcess) stderrReader() io.ReadCloser { return p.stderr.(io.ReadCloser) }

type nopWriteCloser struct{}

func (nopWriteCloser) Write(p []byte) (int, error) { return len(p), nil }
func (nopWriteCloser) Close() error                { return nil }
