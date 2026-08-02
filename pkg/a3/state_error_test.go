// Test overview:
//
// System under test: process outcomes when conversation-state persistence fails.
// These tests exercise persistence errors for both running and already-exited provider processes.
// The suite protects callers from losing state failures behind otherwise successful process completion.

package a3

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProcessWaitSurfacesStatePersistenceErrors(t *testing.T) {
	t.Parallel()

	statePath := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(statePath, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	fake := newFakeRunner()
	client, cleanup := NewClient(withProcessRunner(fake), WithStateDir(statePath))
	defer cleanup()
	process, err := client.Enqueue(context.Background(), Request{Provider: ProviderTestEcho})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	subprocess.finish(nil)
	_, err = process.Wait(context.Background())
	if err == nil || !strings.Contains(err.Error(), "persist running process state") || !strings.Contains(err.Error(), "persist exited process state") {
		t.Fatalf("Wait error = %v, want both state persistence failures", err)
	}
}
