//go:build windows

package a3

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/grafana/a3/pkg/proc"
	"golang.org/x/sys/windows"
)

const windowsOwnerHelper = "A3_WINDOWS_OWNER_HELPER"

func TestWindowsOwnerHelper(t *testing.T) {
	mode := os.Getenv(windowsOwnerHelper)
	if mode == "serve" {
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	if mode != "exit" && mode != "hold" {
		return
	}
	child := exec.Command(os.Args[0], "-test.run=^TestWindowsOwnerHelper$")
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, proc.OwnerEnv+"=") {
			child.Env = append(child.Env, entry)
		}
	}
	child.Env = append(child.Env, windowsOwnerHelper+"=serve")
	child.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP}
	if err := child.Start(); err != nil {
		os.Exit(2)
	}
	if err := os.WriteFile(os.Getenv("A3_WINDOWS_OWNER_PID"), []byte(strconv.Itoa(child.Process.Pid)), 0600); err != nil {
		os.Exit(2)
	}
	if mode == "hold" {
		time.Sleep(time.Minute)
	}
	os.Exit(0)
}

func windowsChildHandle(t *testing.T, pid int) windows.Handle {
	t.Helper()
	h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		state, err := windows.WaitForSingleObject(h, 0)
		if err != nil {
			t.Error(err)
		} else if state == uint32(windows.WAIT_TIMEOUT) {
			if err := windows.TerminateProcess(h, 1); err != nil {
				t.Error(err)
			}
		}
		if err := windows.CloseHandle(h); err != nil {
			t.Error(err)
		}
	})
	return h
}

func assertWindowsChildState(t *testing.T, h windows.Handle, alive bool) {
	t.Helper()
	timeout := uint32(5000)
	want := uint32(windows.WAIT_OBJECT_0)
	if alive {
		timeout = 0
		want = uint32(windows.WAIT_TIMEOUT)
	}
	got, err := windows.WaitForSingleObject(h, timeout)
	if err != nil || got != want {
		t.Errorf("process state=%d error=%v, want state=%d (alive=%v)", got, err, want, alive)
	}
}

func startWindowsOwner(t *testing.T, ctx context.Context, client *Client, mode string) (*Conversation, int, windows.Handle) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "child.pid")
	conversation, err := client.StartCommand(ctx, Request{Provider: TestEcho}, CommandSpec{Path: os.Args[0], Args: []string{"-test.run=^TestWindowsOwnerHelper$"}, Env: []string{windowsOwnerHelper + "=" + mode, "A3_WINDOWS_OWNER_PID=" + file}})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.After(10 * time.Second)
	for {
		data, err := os.ReadFile(file)
		if err == nil {
			pid, err := strconv.Atoi(string(data))
			if err != nil {
				t.Fatal(err)
			}
			return conversation, pid, windowsChildHandle(t, pid)
		}
		select {
		case <-deadline:
			t.Fatal("helper did not start detached child")
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func TestWindowsClientCloseReapsCompletedDescendantOnly(t *testing.T) {
	unrelated := exec.Command(os.Args[0], "-test.run=^TestWindowsOwnerHelper$")
	unrelated.Env = append(os.Environ(), windowsOwnerHelper+"=serve")
	if err := unrelated.Start(); err != nil {
		t.Fatal(err)
	}
	other := windowsChildHandle(t, unrelated.Process.Pid)
	t.Cleanup(func() {
		if err := unrelated.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			t.Error(err)
		}
		var exitErr *exec.ExitError
		if err := unrelated.Wait(); err != nil && !errors.As(err, &exitErr) {
			t.Error(err)
		}
	})
	client := New()
	t.Cleanup(func() {
		if err := client.Close(); err != nil {
			t.Error(err)
		}
	})
	conversation, pid, child := startWindowsOwner(t, t.Context(), client, "exit")
	if _, err := conversation.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertWindowsChildState(t, child, true)
	left, err := client.LeftProcesses()
	if err != nil {
		t.Error(err)
	}
	found := false
	for _, p := range left {
		if p.PID == pid && p.ConversationID == conversation.ID() {
			found = true
		}
	}
	if !found {
		t.Errorf("completed conversation's descendant %d missing from LeftProcesses: %+v", pid, left)
	}
	if err := client.StopLeftProcesses("another-conversation"); err != nil {
		t.Error(err)
	}
	assertWindowsChildState(t, child, true)
	if err := client.Close(); err != nil {
		t.Error(err)
	}
	assertWindowsChildState(t, child, false)
	assertWindowsChildState(t, other, true)
	if err := client.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
}

func TestWindowsClientStopAndCancelEndDescendants(t *testing.T) {
	for _, mode := range []string{"stop", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			client := New()
			t.Cleanup(func() {
				if err := client.Close(); err != nil {
					t.Error(err)
				}
			})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			conversation, _, child := startWindowsOwner(t, ctx, client, "hold")
			if mode == "stop" {
				if err := conversation.Stop(t.Context(), true); err != nil {
					t.Error(err)
				}
			} else {
				cancel()
			}
			_, err := conversation.Wait(t.Context())
			if !errors.Is(err, ErrStopped) {
				t.Errorf("Wait = %v, want ErrStopped", err)
			}
			assertWindowsChildState(t, child, false)
		})
	}
}
