package a3

import (
	"testing"
	"time"
)

func TestExitPreservesFinalOutputWhileStdoutHandlerIsBusy(t *testing.T) {
	t.Parallel()
	runner := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(runner))
	defer cleanup()
	entered := make(chan struct{})
	release := make(chan struct{})
	req := Request{Provider: Codex, OnStdoutLine: func(line string) {
		if line == "first" {
			close(entered)
			<-release
		}
	}}
	conversation, err := client.StartCommand(t.Context(), req, CommandSpec{Path: "provider"})
	if err != nil {
		t.Fatal(err)
	}
	child := runner.waitForProcess(t)
	child.stdout.WriteString("first\n")
	<-entered
	child.stdout.WriteString("final\n")
	child.finish(nil)
	time.Sleep(time.Second)
	close(release)
	result, err := conversation.Wait(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if result.Output != "first\nfinal\n" {
		t.Fatalf("captured output = %q", result.Output)
	}
}
