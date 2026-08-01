// Test overview:
//
// System under test: the Client max-concurrency limiter around provider process startup.
// These tests exercise blocking behavior, cancellation while waiting, default limits, unlimited mode, and slot release on errors.
// The suite protects process scheduling so concurrent agent work remains bounded without deadlocking callers.

package a3

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// TestMaxConcurrentLimitEnforced verifies the client runs at most N provider
// subprocesses at once and queues additional starts until a slot frees.
func TestMaxConcurrentLimitEnforced(t *testing.T) {
	t.Parallel()
	fake := newFakeRunner()
	c, cleanup := NewClient(WithProcessRunner(fake), WithStateDir(t.TempDir()), WithMaxConcurrent(3))
	defer cleanup()

	procs := make([]*fakeProcess, 0, 3)
	for i := 0; i < 3; i++ {
		if _, err := c.Start(context.Background(), Request{Provider: ProviderTestEcho}); err != nil {
			t.Fatalf("start %d: %v", i, err)
		}
		procs = append(procs, fake.waitForProcess(t))
	}

	// A 4th start must block until a slot frees.
	started := make(chan struct{})
	go func() {
		if _, err := c.Start(context.Background(), Request{Provider: ProviderTestEcho}); err != nil {
			return
		}
		close(started)
	}()

	select {
	case p := <-fake.started:
		t.Fatalf("4th process started before a slot freed: %#v", p)
	case <-time.After(100 * time.Millisecond):
		// expected: still blocked.
	}

	// Free one slot; the 4th must now proceed.
	procs[0].finish(nil)
	p4 := fake.waitForProcess(t)
	if p4 == nil {
		t.Fatal("4th process did not start after a slot freed")
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("4th Start did not return after a slot freed")
	}

	procs[1].finish(nil)
	procs[2].finish(nil)
	p4.finish(nil)
}

// TestMaxConcurrentContextCancellationWhileWaiting verifies a queued start
// returns ctx.Err() when its context is cancelled and never spawns a process.
func TestMaxConcurrentContextCancellationWhileWaiting(t *testing.T) {
	t.Parallel()
	fake := newFakeRunner()
	c, cleanup := NewClient(WithProcessRunner(fake), WithStateDir(t.TempDir()), WithMaxConcurrent(3))
	defer cleanup()

	procs := make([]*fakeProcess, 0, 3)
	for i := 0; i < 3; i++ {
		if _, err := c.Start(context.Background(), Request{Provider: ProviderTestEcho}); err != nil {
			t.Fatalf("start %d: %v", i, err)
		}
		procs = append(procs, fake.waitForProcess(t))
	}

	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		_, err := c.Start(ctx, Request{Provider: ProviderTestEcho})
		errc <- err
	}()

	// Give the queued start time to block on the semaphore.
	time.Sleep(50 * time.Millisecond)
	cancel()

	select {
	case err := <-errc:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled Start did not return")
	}

	select {
	case p := <-fake.started:
		t.Fatalf("cancelled start spawned a process: %#v", p)
	default:
	}

	for _, p := range procs {
		p.finish(nil)
	}
}

// TestMaxConcurrentDefaultsToThree verifies a Client created without the option
// enforces a limit of 3.
func TestMaxConcurrentDefaultsToThree(t *testing.T) {
	t.Parallel()
	fake := newFakeRunner()
	c, cleanup := NewClient(WithProcessRunner(fake), WithStateDir(t.TempDir()))
	defer cleanup()

	procs := make([]*fakeProcess, 0, 3)
	for i := 0; i < 3; i++ {
		if _, err := c.Start(context.Background(), Request{Provider: ProviderTestEcho}); err != nil {
			t.Fatalf("start %d: %v", i, err)
		}
		procs = append(procs, fake.waitForProcess(t))
	}

	go func() {
		_, _ = c.Start(context.Background(), Request{Provider: ProviderTestEcho})
	}()

	select {
	case p := <-fake.started:
		t.Fatalf("4th process started under default limit: %#v", p)
	case <-time.After(100 * time.Millisecond):
	}

	procs[0].finish(nil)
	p4 := fake.waitForProcess(t)
	procs[1].finish(nil)
	procs[2].finish(nil)
	p4.finish(nil)
}

// TestMaxConcurrentUnlimited verifies WithMaxConcurrent(0) disables the limit so
// many concurrent starts all proceed without blocking.
func TestMaxConcurrentUnlimited(t *testing.T) {
	t.Parallel()
	fake := newFakeRunner()
	c, cleanup := NewClient(WithProcessRunner(fake), WithStateDir(t.TempDir()), WithMaxConcurrent(0))
	defer cleanup()

	const n = 8
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = c.Start(context.Background(), Request{Provider: ProviderTestEcho})
		}()
	}

	procs := make([]*fakeProcess, 0, n)
	for i := 0; i < n; i++ {
		procs = append(procs, fake.waitForProcess(t))
	}
	wg.Wait()
	for _, p := range procs {
		p.finish(nil)
	}
}

// TestMaxConcurrentSlotReleasedOnStartProcessError verifies a failed
// StartProcess releases the acquired slot so subsequent starts are not blocked.
func TestMaxConcurrentSlotReleasedOnStartProcessError(t *testing.T) {
	t.Parallel()
	fake := newFakeRunner()
	fake.failNext = 1
	c, cleanup := NewClient(WithProcessRunner(fake), WithStateDir(t.TempDir()), WithMaxConcurrent(1))
	defer cleanup()

	if _, err := c.Start(context.Background(), Request{Provider: ProviderTestEcho}); err == nil {
		t.Fatal("expected StartProcess error")
	}

	// The single slot must be free again.
	done := make(chan struct{})
	go func() {
		if _, err := c.Start(context.Background(), Request{Provider: ProviderTestEcho}); err != nil {
			t.Errorf("second start: %v", err)
		}
		close(done)
	}()
	p := fake.waitForProcess(t)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("second Start blocked: slot was leaked on StartProcess error")
	}
	p.finish(nil)
}
