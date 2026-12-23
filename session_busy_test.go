package a3

import (
	"errors"
	"syscall"
	"testing"
)

func TestBusySessionHasTypedFailureAndStreamEvent(t *testing.T) {
	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	run, err := client.Start(t.Context(), Request{Provider: Codex, Continuation: "busy", Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	p := fake.waitForProcess(t)
	waitForRPCCommands(t, p.stdin, 1)
	p.stdout.WriteString("{\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{}}\n")
	waitForRPCCommands(t, p.stdin, 2)
	p.stdout.WriteString("{\"jsonrpc\":\"2.0\",\"id\":2,\"error\":{\"code\":-32600,\"message\":\"thread busy already has an active writer\"}}\n")
	p.waitForSignal(t, syscall.SIGTERM)
	p.finish(nil)
	if _, err := run.Wait(t.Context()); !errors.Is(err, ErrSessionBusy) {
		t.Fatalf("Wait = %v", err)
	}
	n := 0
	for e := range run.Stream(t.Context()) {
		if busy, ok := e.(SessionBusyEvent); ok {
			n++
			if busy.Continuation != "busy" {
				t.Fatalf("busy=%+v", busy)
			}
		}
	}
	if n != 1 {
		t.Fatalf("got %d busy events", n)
	}
}
