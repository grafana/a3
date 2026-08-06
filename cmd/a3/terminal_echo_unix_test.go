//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris

package main

import (
	"context"
	"errors"
	"io"
	"os"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/grafana/a3"
	"golang.org/x/sys/unix"
)

func TestForwardInteractiveInputDoesNotEchoSecretResponse(t *testing.T) {
	terminal, stdin, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	before, err := getTerminalState(int(stdin.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := terminal.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			t.Errorf("close terminal: %v", err)
		}
		if err := stdin.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			t.Errorf("close stdin: %v", err)
		}
	})

	conversation := &signalingInteractiveConversation{replied: make(chan a3.InteractionResponse, 1)}
	interactions := make(chan a3.InteractionEvent, 1)
	interactions <- a3.InteractionEvent{
		ID: "token-1", Status: a3.StatusRunning, AllowText: true, Secret: true,
	}
	close(interactions)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var input recordingWriteCloser
	go forwardInteractiveInput(ctx, stdin, &input, conversation, interactions, io.Discard)

	deadline := time.Now().Add(time.Second)
	for terminalEchoEnabled(t, stdin) && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if terminalEchoEnabled(t, stdin) {
		t.Fatal("terminal echo remained enabled for secret interaction")
	}
	if _, err := terminal.Write([]byte("super-secret\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case response := <-conversation.replied:
		if response.Text != "super-secret" {
			t.Fatalf("response text = %q, want secret", response.Text)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for secret response")
	}
	deadline = time.Now().Add(time.Second)
	for !terminalEchoEnabled(t, stdin) && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !terminalEchoEnabled(t, stdin) {
		t.Fatal("terminal echo was not restored after secret interaction")
	}
	after, err := getTerminalState(int(stdin.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("terminal state after secret input = %#v, want original %#v", after, before)
	}
	echoed := make([]byte, 64)
	n := 0
	poll := []unix.PollFd{{Fd: int32(terminal.Fd()), Events: unix.POLLIN}}
	ready, err := unix.Poll(poll, 0)
	if err != nil {
		t.Fatal(err)
	}
	if ready > 0 {
		n, err = unix.Read(int(terminal.Fd()), echoed)
		if err != nil && !errors.Is(err, syscall.EAGAIN) {
			t.Fatal(err)
		}
	}
	if strings.Contains(string(echoed[:n]), "super-secret") {
		t.Fatalf("terminal echoed secret response: %q", echoed[:n])
	}
}

func terminalEchoEnabled(t *testing.T, terminal *os.File) bool {
	t.Helper()
	state, err := getTerminalState(int(terminal.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	return state.Lflag&syscall.ECHO != 0
}

type signalingInteractiveConversation struct {
	replied chan a3.InteractionResponse
}

func (c *signalingInteractiveConversation) InteractionReply(_ context.Context, _ string, response a3.InteractionResponse) error {
	c.replied <- response
	return nil
}
