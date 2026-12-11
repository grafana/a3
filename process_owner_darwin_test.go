package a3

import (
	"errors"
	"os/exec"
	"testing"

	"github.com/grafana/a3/pkg/proc"
)

func TestCloseReportsHiddenDetachedProcessOwnership(t *testing.T) {
	unrelated := exec.Command("/bin/sleep", "30")
	if err := unrelated.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unrelated.Process.Kill(); _ = unrelated.Wait() })
	client := New()
	t.Cleanup(func() { _ = client.Close() })
	conversation, pid := startOwnerHelper(t, client, "exit-system")
	if _, err := conversation.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, ok := proc.Unmarked(pid); !ok {
		t.Skip("Unmarked did not identify a hidden-environment child on this macOS")
	}
	if !processAlive(pid) {
		t.Fatal("normal exit did not leave detached child running")
	}
	err := client.Close()
	if !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("Close = %v, want ErrUnsupported for hidden ownership", err)
	}
	if !processAlive(unrelated.Process.Pid) {
		t.Fatal("Close killed an unrelated process")
	}
	if !processAlive(pid) {
		t.Fatal("Close killed a process without ownership proof")
	}
	if again := client.Close(); again != err {
		t.Fatalf("repeated Close = %v, want retained error %v", again, err)
	}
}
