// Test overview:
//
// System under test: Client concurrency scheduling.
// These tests protect the default bounded limit and explicit unlimited mode.

package a3

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestClientDefaultConcurrencyIsThree(t *testing.T) {
	t.Parallel()
	fake := newFakeRunner()
	client, cleanup := NewClient(withProcessRunner(fake), WithStateDir(t.TempDir()))
	defer cleanup()

	processes := make([]*Process, 0, 4)
	active := make([]*fakeProcess, 0, 3)
	for i := 0; i < 3; i++ {
		process, err := client.Enqueue(context.Background(), Request{Provider: ProviderTestEcho})
		if err != nil {
			t.Fatal(err)
		}
		processes = append(processes, process)
		active = append(active, fake.waitForProcess(t))
	}
	queued, err := client.Enqueue(context.Background(), Request{Provider: ProviderTestEcho})
	if err != nil {
		t.Fatal(err)
	}
	processes = append(processes, queued)
	select {
	case process := <-fake.started:
		t.Fatalf("fourth process started under default limit: %#v", process)
	case <-time.After(25 * time.Millisecond):
	}

	active[0].finish(nil)
	fourth := fake.waitForProcess(t)
	for _, process := range active[1:] {
		process.finish(nil)
	}
	fourth.finish(nil)
	for _, process := range processes {
		if _, err := process.Wait(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestClientUnlimitedConcurrencyStartsEveryProcess(t *testing.T) {
	t.Parallel()
	fake := newFakeRunner()
	client, cleanup := NewClient(withProcessRunner(fake), WithStateDir(t.TempDir()), WithMaxConcurrent(0))
	defer cleanup()

	const count = 8
	processes := make([]*Process, count)
	var enqueueWG sync.WaitGroup
	for i := range processes {
		enqueueWG.Add(1)
		go func(i int) {
			defer enqueueWG.Done()
			process, err := client.Enqueue(context.Background(), Request{Provider: ProviderTestEcho})
			if err != nil {
				t.Errorf("enqueue: %v", err)
				return
			}
			processes[i] = process
		}(i)
	}
	active := make([]*fakeProcess, 0, count)
	for range count {
		active = append(active, fake.waitForProcess(t))
	}
	enqueueWG.Wait()
	for _, process := range active {
		process.finish(nil)
	}
	for _, process := range processes {
		if _, err := process.Wait(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
}
