package proc

// Grafana-local patch tests; not in upstream github.com/grafana/a3.

import (
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"slices"
	"syscall"
	"testing"
)

func TestProcargsEnv(t *testing.T) {
	buf := binary.LittleEndian.AppendUint32(nil, 2)
	buf = append(buf, "/usr/bin/tool\x00\x00\x00\x00tool\x00--flag\x00A=1\x00B=x=y\x00\x00\x00junk\x00"...)
	if got, want := procargsEnv(buf), []string{"A=1", "B=x=y"}; !slices.Equal(got, want) {
		t.Fatalf("procargsEnv = %q, want %q", got, want)
	}
	if got := procargsEnv([]byte{1}); got != nil {
		t.Fatalf("procargsEnv(short) = %q, want nil", got)
	}
}

func TestKillRefsSkipsAReusedID(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	refs, err := Descendants(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	var ref ProcessRef
	for _, candidate := range refs {
		if candidate.PID == cmd.Process.Pid {
			ref = candidate
		}
	}
	if ref.PID == 0 {
		t.Fatal("Descendants did not list the child")
	}
	// Another start time names another process that has the same ID.
	if err := KillRefs([]ProcessRef{{PID: ref.PID, Start: ref.Start + 1}}); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatal("KillRefs ended a process whose start time did not match")
	}
	if err := KillRefs([]ProcessRef{ref}); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if cmd.ProcessState == nil || cmd.ProcessState.Success() {
		t.Fatal("KillRefs did not end the listed child")
	}
}

// macOS 27 hides the environment of its own programs, so the mark on
// /bin/sleep cannot be read; a program the system shows the environment of
// is not unmarked.
func TestUnmarkedFindsAProcessWhoseEnvironmentTheSystemHides(t *testing.T) {
	cmd := exec.Command("/bin/sleep", "30")
	cmd.Env = append(os.Environ(), OwnerEnv+"=a3-test/unmarked")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	owned, err := OwnedProcesses("a3-test")
	if err != nil && !errors.Is(err, errors.ErrUnsupported) {
		t.Fatal(err)
	}
	if slices.ContainsFunc(owned, func(process OwnedProcess) bool { return process.PID == cmd.Process.Pid }) {
		t.Skip("this macOS shows the environment of its own programs")
	}
	process, ok := Unmarked(cmd.Process.Pid)
	if !ok {
		t.Fatal("Unmarked did not find the sleep whose mark cannot be read")
	}
	if process.Ref.PID != cmd.Process.Pid || process.Ref.Start == 0 || !slices.Equal(process.Args, []string{"/bin/sleep", "30"}) {
		t.Fatalf("Unmarked = %+v", process)
	}
	if _, ok := Unmarked(os.Getpid()); ok {
		t.Fatal("the test's own environment is shown, so it is not unmarked")
	}
}
