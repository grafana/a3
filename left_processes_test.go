package a3

// Grafana-local patch tests; not in upstream github.com/grafana/a3.

import (
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/grafana/a3/pkg/proc"
)

func TestStopLeftProcessesRefusesAnIDThatSelectsOtherConversations(t *testing.T) {
	client := New()
	t.Cleanup(func() { _ = client.Close() })
	for _, id := range []string{"", "a3-conversation-1/..", "x/y"} {
		if err := client.StopLeftProcesses(id); err == nil {
			t.Fatalf("StopLeftProcesses(%q) succeeded", id)
		}
	}
	left, err := client.LeftProcesses()
	if err != nil || len(left) != 0 {
		t.Fatalf("LeftProcesses = %+v, %v; want none for a new client", left, err)
	}
}

func TestACommandLineIsCutOnARuneBoundary(t *testing.T) {
	long := strings.Repeat("é", maxLeftCommandBytes)
	cut := commandLine([]string{"python3", long})
	if !strings.HasSuffix(cut, "…") || len(cut) > maxLeftCommandBytes+len("…") || !strings.HasPrefix(cut, "python3 é") {
		t.Fatalf("commandLine = %q", cut)
	}
	if strings.ContainsRune(strings.TrimSuffix(cut, "…"), '\uFFFD') {
		t.Fatalf("commandLine cut a rune: %q", cut)
	}
	if got := commandLine([]string{"python3", "-m", "http.server"}); got != "python3 -m http.server" {
		t.Fatalf("commandLine = %q", got)
	}
}

const leftHelperEnv = "A3_LEFT_PROCESS_HELPER"

// TestLeftProcessHelper is not a test. Run with leftHelperEnv set, it stands
// in for a dev server.
func TestLeftProcessHelper(t *testing.T) {
	if os.Getenv(leftHelperEnv) != "" {
		time.Sleep(30 * time.Second)
		os.Exit(0)
	}
}

func TestALeftProcessNamesItsConversationAndStops(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("owned-process environment scanning is Unix-only")
	}
	client := New()
	t.Cleanup(func() { _ = client.Close() })
	// A system binary such as /bin/sleep hides its environment, so the child
	// is this test binary.
	server := exec.Command(os.Args[0], "-test.run=^TestLeftProcessHelper$")
	server.Env = append(os.Environ(), leftHelperEnv+"=1", proc.OwnerEnv+"="+client.owner+"/a3-conversation-1/child")
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Process.Kill(); _ = server.Wait() })

	// The child reads as owned once it has run exec.
	var left []LeftProcess
	for range 100 {
		var err error
		if left, err = client.LeftProcesses(); err != nil {
			t.Fatal(err)
		}
		if len(left) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	want := LeftProcess{PID: server.Process.Pid, ConversationID: "a3-conversation-1", Command: os.Args[0] + " -test.run=^TestLeftProcessHelper$"}
	if len(left) != 1 || left[0] != want {
		t.Fatalf("LeftProcesses = %+v, want %+v", left, want)
	}
	if err := client.StopLeftProcesses("a3-conversation-2"); err != nil {
		t.Fatal(err)
	}
	if left, _ := client.LeftProcesses(); len(left) != 1 {
		t.Fatalf("another conversation's stop ended %+v", left)
	}
	if err := client.StopLeftProcesses("a3-conversation-1"); err != nil {
		t.Fatal(err)
	}
	if err := server.Wait(); err == nil {
		t.Fatal("the process exited by itself; want it killed")
	}
}
