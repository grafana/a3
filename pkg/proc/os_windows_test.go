//go:build windows

package proc

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestWindowsJobObjectKillsGrandchildOnKill(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Spawn PowerShell, which launches a sleeping child powershell.exe and prints its PID.
	script := "$c = Start-Process -FilePath powershell.exe -ArgumentList '-NoProfile','-Command','Start-Sleep -Seconds 30' -WindowStyle Hidden -PassThru; Write-Output $c.Id; Start-Sleep -Seconds 30"
	p, err := start(ctx, Command{
		Path: "powershell.exe",
		Args: []string{"-NoProfile", "-Command", script},
	})
	if err != nil {
		t.Fatalf("start failed: %v", err)
	}

	line, err := bufio.NewReader(p.Stdout()).ReadString('\n')
	if err != nil {
		_ = p.Kill()
		t.Fatalf("read grandchild pid: %v", err)
	}
	grandchildPID, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil || grandchildPID <= 0 {
		_ = p.Kill()
		t.Fatalf("unexpected grandchild pid %q: %v", line, err)
	}

	// Open a handle to the grandchild before killing the job so we can wait for its exit.
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(grandchildPID))
	if err != nil {
		_ = p.Kill()
		t.Fatalf("open grandchild %d: %v", grandchildPID, err)
	}
	defer func() { _ = windows.CloseHandle(h) }()

	if err := p.Kill(); err != nil {
		t.Fatalf("Kill failed: %v", err)
	}
	_ = p.Wait()

	event, err := windows.WaitForSingleObject(h, 5000)
	if err != nil || event != windows.WAIT_OBJECT_0 {
		t.Fatalf("expected grandchild %d to exit after job termination, got event=%d err=%v", grandchildPID, event, err)
	}
}

func TestWindowsNormalWaitRetainsBackgroundChildUntilKill(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	script := "$c = Start-Process -FilePath powershell.exe -ArgumentList '-NoProfile','-Command','Start-Sleep -Seconds 30' -WindowStyle Hidden -PassThru; Write-Output $c.Id"
	p, err := start(ctx, Command{
		Path: "powershell.exe",
		Args: []string{"-NoProfile", "-Command", script},
	})
	if err != nil {
		t.Fatalf("start failed: %v", err)
	}

	line, err := bufio.NewReader(p.Stdout()).ReadString('\n')
	if err != nil {
		_ = p.Kill()
		t.Fatalf("read background pid: %v", err)
	}
	childPID, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil || childPID <= 0 {
		_ = p.Kill()
		t.Fatalf("unexpected background pid %q: %v", line, err)
	}

	h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, uint32(childPID))
	if err != nil {
		_ = p.Kill()
		t.Fatalf("open background child %d: %v", childPID, err)
	}
	defer func() {
		_ = windows.TerminateProcess(h, 1)
		_ = windows.CloseHandle(h)
	}()

	if err := p.Wait(); err != nil {
		t.Fatalf("Wait failed: %v", err)
	}

	event, err := windows.WaitForSingleObject(h, 250)
	if err != nil {
		t.Fatalf("WaitForSingleObject failed: %v", err)
	}
	if event != uint32(windows.WAIT_TIMEOUT) {
		t.Fatalf("expected background child %d to stay alive after normal Wait, got event=%d", childPID, event)
	}

	if err := p.Kill(); err != nil {
		t.Fatalf("Kill after normal Wait: %v", err)
	}
	event, err = windows.WaitForSingleObject(h, 5000)
	if err != nil || event != windows.WAIT_OBJECT_0 {
		t.Fatalf("background child survived later Kill: state=%d error=%v", event, err)
	}
	if err := p.Kill(); err != nil {
		t.Fatalf("repeated Kill: %v", err)
	}
}

func TestWindowsOwnershipRejectsUnsafeOrUnsupportedRequests(t *testing.T) {
	if err := KillOwned(""); err == nil {
		t.Error("KillOwned accepted empty owner")
	}
	if _, err := OwnedProcesses(""); err == nil {
		t.Error("OwnedProcesses accepted empty owner")
	}
	if _, err := Descendants(os.Getpid()); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("unmanaged Descendants = %v, want ErrUnsupported", err)
	}
	if err := KillRefs([]ProcessRef{{PID: -1, Start: 1}}); err == nil {
		t.Error("KillRefs accepted invalid process identity")
	}
}

func TestWindowsJobOperationsReturnRealHandleErrors(t *testing.T) {
	job := &windowsJob{handle: windows.InvalidHandle}
	if _, err := job.pidsLocked(); err == nil {
		t.Error("invalid job inspection reported success")
	}
	if err := job.killLocked(); err == nil {
		t.Error("invalid job termination reported success")
	}
	if _, err := attachJobObject(0); err == nil {
		t.Error("invalid root assignment reported success")
	}
}

func TestWindowsKillRefsLeavesADifferentProcessIdentityAlive(t *testing.T) {
	// The test runner is never a target: the deliberately stale start time must
	// prevent termination even though the PID is live and accessible.
	if err := KillRefs([]ProcessRef{{PID: os.Getpid(), Start: 1}}); err != nil {
		t.Fatal(err)
	}
}

func TestWindowsKillRefsAcceptsConfirmedExitedProcess(t *testing.T) {
	p, err := start(t.Context(), Command{Path: "powershell.exe", Args: []string{"-NoProfile", "-Command", "Start-Sleep -Seconds 30"}})
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(p.PID()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := windows.CloseHandle(h); err != nil {
			t.Error(err)
		}
	}()
	startTime, err := processStart(h)
	if err != nil {
		t.Fatal(err)
	}
	ref := ProcessRef{PID: p.PID(), Start: startTime}
	if err := p.Kill(); err != nil {
		t.Fatal(err)
	}
	var exitErr *exec.ExitError
	if err := p.Wait(); err != nil && !errors.As(err, &exitErr) {
		t.Fatal(err)
	}
	state, err := windows.WaitForSingleObject(h, 5000)
	if err != nil || state != windows.WAIT_OBJECT_0 {
		t.Fatalf("process did not exit: %d %v", state, err)
	}
	for range 2 {
		if err := KillRefs([]ProcessRef{ref}); err != nil {
			t.Errorf("already-exited identity cleanup: %v", err)
		}
	}
}
