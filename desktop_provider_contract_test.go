package a3

import (
	"context"
	"testing"
)

func TestAntigravityUsesManagedACP(t *testing.T) {
	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	run, err := client.Start(context.Background(), Request{Provider: Provider("antigravity"), Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	p := fake.waitForProcess(t)
	startACPSession(t, p)
	if err := run.Input().Close(); err != nil {
		t.Fatal(err)
	}
	p.stdout.WriteString("{\"jsonrpc\":\"2.0\",\"id\":3,\"result\":{\"stopReason\":\"end_turn\"}}\n")
	waitForClosedStdin(t, p.stdin)
	p.finish(nil)
	if _, err := run.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestCursorSDKDirectoryCanComeFromEnvironment(t *testing.T) {
	node, sdkDir, _ := fakeSDKDir(t)
	t.Setenv("A3_CURSOR_SDK_DIR", sdkDir)
	client := New()
	defer client.Close()
	result, err := client.Ask(t.Context(), Request{Provider: CursorSDK, CommandPath: node, Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Message != "Hello" {
		t.Fatalf("message=%q", result.Message)
	}
}

func TestCursorSDKDoesNotAdvertiseUnsupportedStdinFollowUp(t *testing.T) {
	if processCapabilities(CursorSDK, true).FollowUp {
		t.Fatal("Cursor SDK advertises writable follow-up input despite managing stdin internally")
	}
}
