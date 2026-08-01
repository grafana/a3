// Test overview:
//
// System under test: Client cleanup tracking for active and completed a3 processes.
// These tests exercise cleanup creation, tracked process teardown, finished-process skipping, and idempotent cleanup calls.
// The suite protects callers from leaked provider processes and unsafe repeated shutdown.

package a3

import (
	"context"
	"testing"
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
