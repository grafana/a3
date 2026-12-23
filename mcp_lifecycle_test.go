package a3

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestMCPRequestReturnsWhenProviderExits(t *testing.T) {
	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	run, err := client.Start(t.Context(), Request{Provider: Claude, Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	p := fake.waitForProcess(t)
	waitForRPCCommands(t, p.stdin, 1)
	p.stdout.WriteString("{\"type\":\"control_response\",\"response\":{\"subtype\":\"success\",\"request_id\":\"a3-initialize\"}}\n")
	waitForRPCCommands(t, p.stdin, 2)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := run.MCPToolResource(ctx, "test", "view"); done <- err }()
	commands := waitForRPCCommands(t, p.stdin, 3)
	if !strings.Contains(p.stdin.String(), "mcp_status") || len(commands) != 3 {
		t.Fatal("MCP request was not sent")
	}
	p.finish(errors.New("process exited"))
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("MCP request succeeded after provider exit")
		}
	case <-time.After(300 * time.Millisecond):
		t.Fatal("MCP request remained blocked after provider exit")
	}
}

func TestStopThreadReturnsWhenProviderExits(t *testing.T) {
	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	run, err := client.Start(t.Context(), Request{Provider: Claude, Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	p := fake.waitForProcess(t)
	waitForRPCCommands(t, p.stdin, 1)
	p.stdout.WriteString("{\"type\":\"control_response\",\"response\":{\"subtype\":\"success\",\"request_id\":\"a3-initialize\"}}\n")
	waitForRPCCommands(t, p.stdin, 2)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	run.claudeRPC.HandleLine(`{"type":"system","subtype":"task_started","task_id":"a0b","tool_use_id":"toolu_agent","task_type":"local_agent"}`)
	done := make(chan error, 1)
	go func() { done <- run.StopThread(ctx, "toolu_agent") }()
	commands := waitForRPCCommands(t, p.stdin, 3)
	if !strings.Contains(p.stdin.String(), "stop_task") || len(commands) != 3 {
		t.Fatal("MCP request was not sent")
	}
	p.finish(errors.New("process exited"))
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("MCP request succeeded after provider exit")
		}
	case <-time.After(300 * time.Millisecond):
		t.Fatal("MCP request remained blocked after provider exit")
	}
}
