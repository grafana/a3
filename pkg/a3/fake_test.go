// Test overview:
//
// System under test: Client and Run lifecycle behavior using an in-memory fake process runner.
// These tests exercise ask delegation, stdin handling, cancellation, concurrent run isolation, default workdirs, and output logs.
// The suite protects core orchestration behavior without depending on real provider binaries.

package a3

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestClientLifecycleWithFakeRunner(t *testing.T) {
	t.Parallel()
	fake := newFakeRunner()
	c, cleanup := NewClient(WithProcessRunner(fake), WithStateDir(t.TempDir()))
	defer cleanup()
	run, err := c.Start(context.Background(), Request{Provider: ProviderTestEcho})
	if err != nil {
		t.Fatal(err)
	}
	if run.ID() == "" {
		t.Fatal("empty run id")
	}
	if err := run.Send(context.Background(), Message{Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	fake.last.stdout.WriteString("out\n")
	fake.last.stderr.WriteString("err\n")
	fake.last.finish(nil)
	result, err := run.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Output != "out\n" || result.Stderr != "err\n" || result.ExitCode != 0 {
		t.Fatalf("unexpected result: %#v", result)
	}
	if got := fake.last.stdin.String(); got != "hello\n" {
		t.Fatalf("stdin = %q", got)
	}
}

func TestClientAskDelegatesToRunLifecycle(t *testing.T) {
	t.Parallel()
	fake := newFakeRunner()
	c, cleanup := NewClient(WithProcessRunner(fake), WithStateDir(t.TempDir()))
	defer cleanup()
	go func() {
		p := fake.waitForProcess(t)
		p.stdout.WriteString("answer\n")
		p.finish(nil)
	}()
	result, err := c.Ask(context.Background(), Request{Provider: ProviderTestEcho, Prompt: "question"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Output != "answer\n" {
		t.Fatalf("output = %q", result.Output)
	}
	if got := fake.last.stdin.String(); got != "question\n" {
		t.Fatalf("stdin = %q", got)
	}
	if !fake.last.stdinClosed {
		t.Fatal("stdin was not closed")
	}
}

func TestClientAskClosesProviderStdinWhenPromptIsPassedAsArgs(t *testing.T) {
	t.Parallel()
	fake := newFakeRunner()
	c, cleanup := NewClient(WithProcessRunner(fake), WithStateDir(t.TempDir()))
	defer cleanup()
	go func() {
		p := fake.waitForProcess(t)
		p.stdout.WriteString("answer\n")
		p.finish(nil)
	}()
	result, err := c.Ask(context.Background(), Request{Provider: ProviderClaude, Prompt: "question"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Output != "answer\n" {
		t.Fatalf("output = %q", result.Output)
	}
	if got := fake.last.stdin.String(); got != "" {
		t.Fatalf("stdin = %q, want empty because prompt is passed as args", got)
	}
	if !fake.last.stdinClosed {
		t.Fatal("stdin was not closed")
	}
}

func TestRunCancellationAndSignals(t *testing.T) {
	t.Parallel()
	fake := newFakeRunner()
	c, cleanup := NewClient(WithProcessRunner(fake), WithStateDir(t.TempDir()))
	defer cleanup()
	run, err := c.Start(context.Background(), Request{Provider: ProviderTestEcho})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	if _, err := run.Wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Wait error = %v, want deadline", err)
	}
	go func() {
		time.Sleep(5 * time.Millisecond)
		fake.last.finish(nil)
	}()
	if err := run.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if fake.last.signal != syscall.SIGTERM {
		t.Fatalf("signal = %v", fake.last.signal)
	}
}

func TestConcurrentRunsAreIndependent(t *testing.T) {
	t.Parallel()
	fake := newFakeRunner()
	c, cleanup := NewClient(WithProcessRunner(fake), WithStateDir(t.TempDir()))
	defer cleanup()
	run1, err := c.Start(context.Background(), Request{Provider: ProviderTestEcho})
	if err != nil {
		t.Fatal(err)
	}
	p1 := fake.last
	run2, err := c.Start(context.Background(), Request{Provider: ProviderTestEcho})
	if err != nil {
		t.Fatal(err)
	}
	p2 := fake.last
	p2.stdout.WriteString("two\n")
	p2.finish(nil)
	p1.stdout.WriteString("one\n")
	p1.finish(nil)
	r2, err := run2.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	r1, err := run1.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if r1.Output != "one\n" || r2.Output != "two\n" {
		t.Fatalf("outputs = %q %q", r1.Output, r2.Output)
	}
}

func TestClientStartDefaultsWorkdirToCurrentDirectory(t *testing.T) {
	stateDir := t.TempDir()
	cwd := t.TempDir()
	t.Chdir(cwd)

	fake := newFakeRunner()
	c, cleanup := NewClient(WithProcessRunner(fake), WithStateDir(stateDir))
	defer cleanup()

	run, err := c.Start(context.Background(), Request{Provider: ProviderTestEcho})
	if err != nil {
		t.Fatal(err)
	}
	if fake.last.spec.Workdir != cwd {
		t.Fatalf("Workdir = %q, want %q", fake.last.spec.Workdir, cwd)
	}

	runs, err := ListRuns(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 {
		t.Fatalf("runs = %d, want 1", len(runs))
	}
	if runs[0].Workdir != cwd {
		t.Fatalf("state Workdir = %q, want %q", runs[0].Workdir, cwd)
	}

	fake.last.finish(nil)
	if _, err := run.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestClientStartWritesOutputLogs(t *testing.T) {
	t.Parallel()

	logDir := t.TempDir()
	fake := newFakeRunner()
	c, cleanup := NewClient(WithProcessRunner(fake), WithStateDir(t.TempDir()))
	defer cleanup()
	run, err := c.Start(context.Background(), Request{
		Provider:     ProviderTestEcho,
		OutputLogDir: logDir,
	})
	if err != nil {
		t.Fatal(err)
	}

	fake.last.stdout.WriteString("out\n")
	fake.last.stderr.WriteString("err\n")
	fake.last.finish(nil)
	result, err := run.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Output != "out\n" || result.Stderr != "err\n" {
		t.Fatalf("result = %#v", result)
	}
	if len(result.OutputLogPaths) != 2 {
		t.Fatalf("OutputLogPaths = %#v, want stdout and stderr", result.OutputLogPaths)
	}

	entries, err := os.ReadDir(logDir)
	if err != nil {
		t.Fatal(err)
	}
	// Raw stdout + raw stderr logs only.
	if len(entries) != 2 {
		t.Fatalf("len(entries) = %d, want 2", len(entries))
	}
	logs := map[string]string{}
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(logDir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		logs[entry.Name()] = string(data)
	}
	if !hasLog(logs, "stdout", "out\n") || !hasLog(logs, "stderr", "err\n") {
		t.Fatalf("logs = %#v", logs)
	}
	if got := result.OutputLogPaths["stdout"]; got == "" || !strings.Contains(filepath.Base(got), result.RunID) {
		t.Fatalf("stdout log path = %q, want path containing run id %q", got, result.RunID)
	}
	if got := result.OutputLogPaths["stderr"]; got == "" || !strings.Contains(filepath.Base(got), result.RunID) {
		t.Fatalf("stderr log path = %q, want path containing run id %q", got, result.RunID)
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

type fakeRunner struct {
	mu       sync.Mutex
	last     *fakeProcess
	next     int
	failNext int
	started  chan *fakeProcess
}

func newFakeRunner() *fakeRunner {
	return &fakeRunner{started: make(chan *fakeProcess, 16)}
}

func (r *fakeRunner) StartProcess(_ context.Context, spec CommandSpec) (process, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failNext > 0 {
		r.failNext--
		return nil, errors.New("fake start failure")
	}
	r.next++
	p := &fakeProcess{
		pid:    1000 + r.next,
		pgid:   2000 + r.next,
		stdin:  &bytes.Buffer{},
		stdout: newBlockingBuffer(),
		stderr: newBlockingBuffer(),
		done:   make(chan error, 1),
		killCh: make(chan struct{}, 1),
		spec:   spec,
	}
	r.last = p
	r.started <- p
	return p, nil
}

func (r *fakeRunner) waitForProcess(t *testing.T) *fakeProcess {
	t.Helper()
	select {
	case p := <-r.started:
		return p
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for process")
	}
	return nil
}

type fakeProcess struct {
	pid         int
	pgid        int
	stdin       *bytes.Buffer
	stdinClosed bool
	stdout      *blockingBuffer
	stderr      *blockingBuffer
	done        chan error
	killCh      chan struct{}
	spec        CommandSpec
	signal      syscall.Signal
	killed      bool
}

func (p *fakeProcess) PID() int  { return p.pid }
func (p *fakeProcess) PGID() int { return p.pgid }
func (p *fakeProcess) Stdin() io.WriteCloser {
	return trackedWriteCloser{Buffer: p.stdin, closed: &p.stdinClosed}
}
func (p *fakeProcess) Stdout() io.Reader { return p.stdout }
func (p *fakeProcess) Stderr() io.Reader { return p.stderr }
func (p *fakeProcess) Wait() error       { return <-p.done }
func (p *fakeProcess) Signal(sig os.Signal) error {
	p.signal = sig.(syscall.Signal)
	return nil
}
func (p *fakeProcess) Kill() error {
	p.killed = true
	select {
	case p.killCh <- struct{}{}:
	default:
	}
	return nil
}
func (p *fakeProcess) finish(err error) {
	p.stdout.Close()
	p.stderr.Close()
	p.done <- err
}

type trackedWriteCloser struct {
	*bytes.Buffer
	closed *bool
}

func (w trackedWriteCloser) Close() error {
	*w.closed = true
	return nil
}

type blockingBuffer struct {
	mu     sync.Mutex
	cond   *sync.Cond
	buf    bytes.Buffer
	closed bool
}

func newBlockingBuffer() *blockingBuffer {
	b := &blockingBuffer{}
	b.cond = sync.NewCond(&b.mu)
	return b
}

func (b *blockingBuffer) WriteString(s string) {
	b.mu.Lock()
	_, _ = b.buf.WriteString(s)
	b.cond.Broadcast()
	b.mu.Unlock()
}

func (b *blockingBuffer) Read(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for b.buf.Len() == 0 && !b.closed {
		b.cond.Wait()
	}
	if b.buf.Len() == 0 && b.closed {
		return 0, io.EOF
	}
	return b.buf.Read(p)
}

func (b *blockingBuffer) Close() {
	b.mu.Lock()
	b.closed = true
	b.cond.Broadcast()
	b.mu.Unlock()
}
