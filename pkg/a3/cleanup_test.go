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

func TestNewClientReturnsCleanup(t *testing.T) {
	t.Parallel()
	c, cleanup := NewClient(WithProcessRunner(newFakeRunner()), WithStateDir(t.TempDir()))
	if c == nil {
		t.Fatal("nil client")
	}
	if cleanup == nil {
		t.Fatal("nil cleanup")
	}
	if err := cleanup(); err != nil {
		t.Fatalf("cleanup error: %v", err)
	}
}

func TestCleanupTearsDownTrackedRuns(t *testing.T) {
	t.Parallel()
	fake := newFakeRunner()
	c, cleanup := NewClient(WithProcessRunner(fake), WithStateDir(t.TempDir()))

	const n = 3
	procs := make([]*fakeProcess, 0, n)
	for i := 0; i < n; i++ {
		if _, err := c.Start(context.Background(), Request{Provider: ProviderTestEcho}); err != nil {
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
	c, cleanup := NewClient(WithProcessRunner(fake), WithStateDir(t.TempDir()))

	run, err := c.Start(context.Background(), Request{Provider: ProviderTestEcho})
	if err != nil {
		t.Fatal(err)
	}
	p := fake.waitForProcess(t)
	p.finish(nil)
	if _, err := run.Wait(context.Background()); err != nil {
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

func TestCleanupIsIdempotent(t *testing.T) {
	t.Parallel()
	fake := newFakeRunner()
	c, cleanup := NewClient(WithProcessRunner(fake), WithStateDir(t.TempDir()))

	if _, err := c.Start(context.Background(), Request{Provider: ProviderTestEcho}); err != nil {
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
	client, cleanup := NewClient(WithProcessRunner(fake), WithStateDir(t.TempDir()))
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
				_, err := client.Start(context.Background(), Request{Provider: ProviderTestEcho})
				return err
			},
		},
		{
			name: "exact command",
			start: func() error {
				_, err := client.StartCommand(context.Background(), Request{Provider: ProviderCodex}, CommandSpec{Path: "codex", Args: []string{"app-server"}})
				return err
			},
		},
		{
			name: "task",
			start: func() error {
				_, err := client.StartTask(context.Background(), TaskRequest{Name: "closed", Request: Request{Provider: ProviderTestEcho}})
				return err
			},
		},
		{
			name: "ask",
			start: func() error {
				_, err := client.Ask(context.Background(), Request{Provider: ProviderTestEcho})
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

func TestCleanupUnblocksQueuedStartWithoutLaunchingIt(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := NewClient(
		WithProcessRunner(fake),
		WithStateDir(t.TempDir()),
		WithMaxConcurrent(1),
	)

	if _, err := client.Start(context.Background(), Request{Provider: ProviderTestEcho}); err != nil {
		t.Fatal(err)
	}
	active := fake.waitForProcess(t)
	go func() {
		<-active.killCh
		active.finish(nil)
	}()

	attempting := make(chan struct{})
	startErr := make(chan error, 1)
	go func() {
		close(attempting)
		_, err := client.StartCommand(context.Background(), Request{Provider: ProviderCodex}, CommandSpec{Path: "queued"})
		startErr <- err
	}()
	<-attempting

	if err := cleanup(); err != nil {
		t.Fatal(err)
	}
	if err := <-startErr; !errors.Is(err, ErrClientClosed) {
		t.Fatalf("queued start error = %v, want ErrClientClosed", err)
	}
	select {
	case subprocess := <-fake.started:
		t.Fatalf("queued process launched during cleanup: %#v", subprocess)
	default:
	}
}

func TestCleanupRacingInFlightStartOwnsTheProcess(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	runner := &gatedStartRunner{
		delegate: fake,
		entered:  make(chan struct{}),
		proceed:  make(chan struct{}),
	}
	client, cleanup := NewClient(WithProcessRunner(runner), WithStateDir(t.TempDir()))

	type startResult struct {
		process *Process
		err     error
	}
	started := make(chan startResult, 1)
	go func() {
		process, err := client.StartCommand(context.Background(), Request{Provider: ProviderCodex}, CommandSpec{Path: "gated"})
		started <- startResult{process: process, err: err}
	}()
	<-runner.entered

	cleaned := make(chan error, 1)
	go func() { cleaned <- cleanup() }()
	select {
	case err := <-cleaned:
		t.Fatalf("cleanup returned before in-flight start was resolved: %v", err)
	case <-time.After(20 * time.Millisecond):
	}

	close(runner.proceed)
	subprocess := fake.waitForProcess(t)
	go func() {
		<-subprocess.killCh
		subprocess.finish(nil)
	}()

	gotStart := <-started
	if gotStart.err != nil {
		t.Fatalf("start that won the cleanup race: %v", gotStart.err)
	}
	if err := <-cleaned; err != nil {
		t.Fatal(err)
	}
	if !subprocess.killed {
		t.Fatal("cleanup did not kill the concurrently started process")
	}
	if _, err := gotStart.process.Wait(context.Background()); !errors.Is(err, ErrStopped) {
		t.Fatalf("Wait error = %v, want ErrStopped", err)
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
