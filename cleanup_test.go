// Test overview:
//
// System under test: Client cleanup tracking for active and completed a3 processes.
// These tests exercise cleanup creation, tracked process teardown, finished-process skipping, and idempotent cleanup calls.
// The suite protects callers from leaked provider processes and unsafe repeated shutdown.

package a3

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/grafana/a3/pkg/proc"
)

func TestNewReturnsClient(t *testing.T) {
	t.Parallel()
	c := New(withProcessRunner(newFakeRunner()), WithStateDir(t.TempDir()))
	if c == nil {
		t.Fatal("nil client")
	}
	if err := c.Close(); err != nil {
		t.Fatalf("cleanup error: %v", err)
	}
}

func TestCleanupTearsDownTrackedRuns(t *testing.T) {
	t.Parallel()
	fake := newFakeRunner()
	c, cleanup := newTestClient(withProcessRunner(fake), WithStateDir(t.TempDir()))

	const n = 3
	procs := make([]*fakeProcess, 0, n)
	for i := 0; i < n; i++ {
		if _, err := c.Start(context.Background(), Request{Provider: TestEcho}); err != nil {
			t.Fatal(err)
		}
		procs = append(procs, fake.waitForProcess(t))
	}

	// Finish the processes once cleanup signals them, so cleanup's wait returns.
	for _, p := range procs {
		p := p
		go func() {
			<-p.killCh
			p.finish(nil)
		}()
	}

	if err := cleanup(); err != nil {
		t.Fatalf("cleanup error: %v", err)
	}

	for i, p := range procs {
		if !p.killed {
			t.Fatalf("process %d was not killed by cleanup", i)
		}
	}

	if got := c.trackedCount(); got != 0 {
		t.Fatalf("tracked processes after cleanup = %d, want 0", got)
	}
}

func TestCleanupSkipsFinishedRuns(t *testing.T) {
	t.Parallel()
	fake := newFakeRunner()
	handler := &finishedBarrierHandler{
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	c, cleanup := newTestClient(
		withProcessRunner(fake),
		WithStateDir(t.TempDir()),
		WithHandler(handler),
	)

	run, err := c.Start(context.Background(), Request{Provider: TestEcho})
	if err != nil {
		t.Fatal(err)
	}
	p := fake.waitForProcess(t)
	c.mu.Lock()
	phase := run.phase
	c.mu.Unlock()
	if phase != processRunning {
		t.Fatalf("process phase = %v, want processRunning", phase)
	}
	waitDone := make(chan error, 1)
	go func() {
		_, err := run.Wait(context.Background())
		waitDone <- err
	}()

	// Hold the client lock after the lifecycle handler finishes. Wait must
	// remain blocked until the client has removed the process from tracking.
	c.mu.Lock()
	p.finish(nil)
	<-handler.entered
	close(handler.release)
	select {
	case err := <-waitDone:
		c.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		t.Fatal("Wait returned before the client stopped tracking the process")
	case <-time.After(100 * time.Millisecond):
		c.mu.Unlock()
	}
	if err := <-waitDone; err != nil {
		t.Fatal(err)
	}

	if got := c.trackedCount(); got != 0 {
		t.Fatalf("tracked processes after natural completion = %d, want 0", got)
	}

	if err := cleanup(); err != nil {
		t.Fatalf("cleanup error: %v", err)
	}
	if p.killed {
		t.Fatal("cleanup killed an already-finished process")
	}
}

type finishedBarrierHandler struct {
	entered chan struct{}
	release chan struct{}
}

func (h *finishedBarrierHandler) Started(ctx context.Context, _ ProcessInfo) context.Context {
	return ctx
}

func (h *finishedBarrierHandler) Event(context.Context, Event) {}

func (h *finishedBarrierHandler) Finished(context.Context, Result) {
	close(h.entered)
	<-h.release
}

func TestCleanupIsIdempotent(t *testing.T) {
	t.Parallel()
	fake := newFakeRunner()
	c, cleanup := newTestClient(withProcessRunner(fake), WithStateDir(t.TempDir()))

	if _, err := c.Start(context.Background(), Request{Provider: TestEcho}); err != nil {
		t.Fatal(err)
	}
	p := fake.waitForProcess(t)
	go func() {
		<-p.killCh
		p.finish(nil)
	}()

	if err := cleanup(); err != nil {
		t.Fatalf("first cleanup error: %v", err)
	}
	// Second call must be a safe no-op.
	if err := cleanup(); err != nil {
		t.Fatalf("second cleanup error: %v", err)
	}
}

func TestClientStartsFailClosedAfterCleanup(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake), WithStateDir(t.TempDir()))
	if err := cleanup(); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name  string
		start func() error
	}{
		{
			name: "provider command",
			start: func() error {
				_, err := client.Start(context.Background(), Request{Provider: TestEcho})
				return err
			},
		},
		{
			name: "exact command",
			start: func() error {
				_, err := client.StartCommand(context.Background(), Request{Provider: Codex}, CommandSpec{Path: "codex", Args: []string{"app-server"}})
				return err
			},
		},
		{
			name: "task",
			start: func() error {
				_, err := client.Start(context.Background(), Request{Name: "closed", Provider: TestEcho})
				return err
			},
		},
		{
			name: "ask",
			start: func() error {
				_, err := client.Ask(context.Background(), Request{Provider: TestEcho})
				return err
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if err := test.start(); !errors.Is(err, ErrClientClosed) {
				t.Fatalf("start error = %v, want ErrClientClosed", err)
			}
		})
	}

	select {
	case subprocess := <-fake.started:
		t.Fatalf("process started after cleanup: %#v", subprocess)
	default:
	}
}

func TestCleanupCancelsInFlightProcessStart(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	runner := &gatedStartRunner{
		delegate: fake,
		entered:  make(chan struct{}),
		proceed:  make(chan struct{}),
	}
	client, cleanup := newTestClient(withProcessRunner(runner), WithStateDir(t.TempDir()))

	startErr := make(chan error, 1)
	go func() {
		_, err := client.StartCommand(context.Background(), Request{Provider: Codex}, CommandSpec{Path: "gated"})
		startErr <- err
	}()
	<-runner.entered

	if err := cleanup(); err != nil {
		t.Fatal(err)
	}
	if err := <-startErr; !errors.Is(err, ErrStopped) {
		t.Fatalf("StartCommand error = %v, want ErrStopped", err)
	}
	select {
	case subprocess := <-fake.started:
		t.Fatalf("cleanup allowed starting process to launch: %#v", subprocess)
	default:
	}
	if got := client.trackedCount(); got != 0 {
		t.Fatalf("tracked processes after raced cleanup = %d, want 0", got)
	}
}

type gatedStartRunner struct {
	delegate *fakeRunner
	entered  chan struct{}
	proceed  chan struct{}
	once     sync.Once
}

func (r *gatedStartRunner) StartProcess(ctx context.Context, spec CommandSpec) (proc.Process, error) {
	r.once.Do(func() { close(r.entered) })
	select {
	case <-r.proceed:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return r.delegate.StartProcess(ctx, spec)
}
