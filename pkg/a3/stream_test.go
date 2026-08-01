// Test overview:
//
// System under test: provider-neutral streaming and stop behavior for a3 runs.
// These tests exercise plain stdout fallback, provider JSON deltas, late stream subscribers, response message assembly, and Stop(force).
// The suite protects the streaming API contract from provider-specific output changes.

package a3

import (
	"context"
	"errors"
	"reflect"
	"syscall"
	"testing"
	"time"
)

func TestRunStreamFallsBackToPlainStdout(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := NewClient(WithProcessRunner(fake), WithStateDir(t.TempDir()))
	defer cleanup()

	job, err := client.Start(context.Background(), Request{Provider: ProviderTestEcho})
	if err != nil {
		t.Fatal(err)
	}

	stream := job.Stream(context.Background())
	fake.last.stdout.WriteString("hello\nworld\n")
	fake.last.finish(nil)

	events := collectStream(t, stream)
	want := []StreamEvent{
		{ID: "stdout", Text: "hello\n", Delta: "hello\n"},
		{ID: "stdout", Text: "hello\nworld\n", Delta: "world\n"},
	}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("events = %#v, want %#v", events, want)
	}

	response, err := job.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if response.Message != "hello\nworld\n" {
		t.Fatalf("Message = %q", response.Message)
	}
	if response.Output != "hello\nworld\n" {
		t.Fatalf("Output = %q", response.Output)
	}
}

func TestRunStreamParsesClaudeDeltasWithoutDuplicatingFinalMessage(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := NewClient(WithProcessRunner(fake), WithStateDir(t.TempDir()))
	defer cleanup()

	job, err := client.Start(context.Background(), Request{Provider: ProviderClaude})
	if err != nil {
		t.Fatal(err)
	}

	stream := job.Stream(context.Background())
	fake.last.stdout.WriteString(`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"hel"}}}` + "\n")
	fake.last.stdout.WriteString(`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"lo"}}}` + "\n")
	fake.last.stdout.WriteString(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"hello"}]}}` + "\n")
	fake.last.stdout.WriteString(`{"type":"result","subtype":"success","result":"hello"}` + "\n")
	fake.last.finish(nil)

	events := collectStream(t, stream)
	want := []StreamEvent{
		{ID: "agent", Text: "hel", Delta: "hel"},
		{ID: "agent", Text: "hello", Delta: "lo"},
	}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("events = %#v, want %#v", events, want)
	}

	response, err := job.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if response.Message != "hello" {
		t.Fatalf("Message = %q", response.Message)
	}
}

func TestRunStreamReplaysEventsToLateSubscribers(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := NewClient(WithProcessRunner(fake), WithStateDir(t.TempDir()))
	defer cleanup()

	job, err := client.Start(context.Background(), Request{Provider: ProviderTestEcho})
	if err != nil {
		t.Fatal(err)
	}
	fake.last.stdout.WriteString("ready\n")
	fake.last.finish(nil)
	if _, err := job.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}

	events := collectStream(t, job.Stream(context.Background()))
	want := []StreamEvent{{ID: "stdout", Text: "ready\n", Delta: "ready\n"}}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("events = %#v, want %#v", events, want)
	}
}

func TestClientAskReturnsResponseMessage(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := NewClient(WithProcessRunner(fake), WithStateDir(t.TempDir()))
	defer cleanup()

	go func() {
		p := fake.waitForProcess(t)
		p.stdout.WriteString("answer\n")
		p.finish(nil)
	}()

	response, err := client.Ask(context.Background(), Request{Provider: ProviderTestEcho, Prompt: "question"})
	if err != nil {
		t.Fatal(err)
	}
	if response.Message != "answer\n" {
		t.Fatalf("Message = %q", response.Message)
	}
	if got := fake.last.stdin.String(); got != "question\n" {
		t.Fatalf("stdin = %q", got)
	}
	if !fake.last.stdin.Closed() {
		t.Fatal("stdin was not closed")
	}
}

func TestRunStopSignalsOrKills(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		force     bool
		wantSig   syscall.Signal
		wantKill  bool
		finishErr error
	}{
		{name: "graceful", force: false, wantSig: syscall.SIGTERM},
		{name: "force", force: true, wantKill: true, finishErr: errors.New("killed")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			fake := newFakeRunner()
			client, cleanup := NewClient(WithProcessRunner(fake), WithStateDir(t.TempDir()))
			defer cleanup()
			job, err := client.Start(context.Background(), Request{Provider: ProviderTestEcho})
			if err != nil {
				t.Fatal(err)
			}

			done := make(chan error, 1)
			go func() {
				done <- job.Stop(tt.force)
			}()
			if tt.wantKill {
				select {
				case <-fake.last.killCh:
				case <-time.After(time.Second):
					t.Fatal("timed out waiting for kill")
				}
			}
			fake.last.finish(tt.finishErr)
			if err := <-done; err != nil && tt.finishErr == nil {
				t.Fatal(err)
			}

			if tt.wantKill {
				if !fake.last.killed {
					t.Fatal("process was not killed")
				}
				return
			}
			if fake.last.signal != tt.wantSig {
				t.Fatalf("signal = %v, want %v", fake.last.signal, tt.wantSig)
			}
		})
	}
}

func collectStream(t *testing.T, stream <-chan StreamEvent) []StreamEvent {
	t.Helper()
	var events []StreamEvent
	for event := range stream {
		events = append(events, event)
	}
	return events
}
