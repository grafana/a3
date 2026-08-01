// Test overview:
//
// System under test: Client task execution across named task definitions and multiple agents.
// These tests exercise task lifecycle recording, required task names, and running several agents from one task.
// The suite protects task-level orchestration on top of the lower-level client process API.

package a3

import (
	"context"
	"testing"
	"time"
)

func TestClientStartTaskRecordsLifecycle(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	fake := newFakeRunner()
	c, cleanup := NewClient(WithProcessRunner(fake), WithStateDir(stateDir))
	defer cleanup()

	task, err := c.StartTask(context.Background(), TaskRequest{
		Name: "repo-summary",
		Request: Request{
			Provider: ProviderTestEcho,
			Workdir:  "/tmp/repo",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if task.ID() == "" {
		t.Fatal("empty task id")
	}

	tasks, err := ListTasks(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 {
		t.Fatalf("tasks = %d, want 1", len(tasks))
	}
	got := tasks[0]
	if got.ID != task.ID() || got.Name != "repo-summary" || got.Status != "running" {
		t.Fatalf("unexpected task info: %#v", got)
	}
	if got.Provider != ProviderTestEcho || got.Workdir != "/tmp/repo" {
		t.Fatalf("unexpected task request info: %#v", got)
	}
	if got.PID == 0 || got.PGID == 0 {
		t.Fatalf("missing process identifiers: %#v", got)
	}

	fake.last.stdout.WriteString("done\n")
	fake.last.finish(nil)
	result, err := task.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Output != "done\n" {
		t.Fatalf("output = %q, want done", result.Output)
	}

	waitForTaskStatus(t, stateDir, task.ID(), "exited")
}

func TestStartTaskRequiresName(t *testing.T) {
	t.Parallel()
	c, cleanup := NewClient(WithProcessRunner(newFakeRunner()), WithStateDir(t.TempDir()))
	defer cleanup()

	_, err := c.StartTask(context.Background(), TaskRequest{
		Request: Request{Provider: ProviderTestEcho},
	})
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestClientStartTaskAllowsManyAgents(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	fake := newFakeRunner()
	c, cleanup := NewClient(WithProcessRunner(fake), WithStateDir(stateDir))
	defer cleanup()

	task1, err := c.StartTask(context.Background(), TaskRequest{
		Name:    "planner",
		Request: Request{Provider: ProviderCodex, Workdir: "/tmp/repo"},
	})
	if err != nil {
		t.Fatal(err)
	}
	task2, err := c.StartTask(context.Background(), TaskRequest{
		Name:    "reviewer",
		Request: Request{Provider: ProviderClaude, Workdir: "/tmp/repo"},
	})
	if err != nil {
		t.Fatal(err)
	}

	tasks, err := ListTasks(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 2 {
		t.Fatalf("tasks = %d, want 2", len(tasks))
	}
	got := map[string]TaskInfo{}
	for _, task := range tasks {
		got[task.Name] = task
	}
	if got["planner"].ID != task1.ID() || got["planner"].Provider != ProviderCodex {
		t.Fatalf("planner task = %#v", got["planner"])
	}
	if got["reviewer"].ID != task2.ID() || got["reviewer"].Provider != ProviderClaude {
		t.Fatalf("reviewer task = %#v", got["reviewer"])
	}

	fake.waitForProcess(t).finish(nil)
	fake.waitForProcess(t).finish(nil)
	_, _ = task1.Wait(context.Background())
	_, _ = task2.Wait(context.Background())
}

func waitForTaskStatus(t *testing.T, stateDir, id, status string) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		tasks, err := ListTasks(stateDir)
		if err != nil {
			t.Fatal(err)
		}
		for _, task := range tasks {
			if task.ID == id && task.Status == status {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for task %s status %q", id, status)
}
