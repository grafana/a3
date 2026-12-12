// Tests for the Grafana-local patch that forks the session, sends images and reads the
// session's entries around a turn's prompt. Not in upstream github.com/grafana/a3.
package pi

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/grafana/a3/internal/providers"
)

func startTurn(t *testing.T, turn TurnStart) (*Runtime, *lineInput, *failures) {
	t.Helper()
	input := &lineInput{lines: make(chan string, 8)}
	failed := &failures{}
	runtime := NewRuntime(input, RuntimeCallbacks{Error: failed.add})
	if err := runtime.Start(turn); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	if err := runtime.FinishInput(); err != nil {
		t.Fatalf("FinishInput() error = %v", err)
	}
	return runtime, input, failed
}

func answer(runtime *Runtime, command piCommand, success bool, data string) {
	runtime.HandleLine(`{"type":"response","id":"` + command.ID + `","command":"` + command.Type + `","success":` +
		strconv.FormatBool(success) + `,"error":"Entry not found","data":` + data + `}`)
}

func expect(t *testing.T, input *lineInput, kind string) piCommand {
	t.Helper()
	command := input.next(t)
	if command.Type != kind {
		t.Fatalf("command = %+v, want %s", command, kind)
	}
	return command
}

// settle ends the run and answers the session state.
func settle(t *testing.T, runtime *Runtime, input *lineInput) {
	t.Helper()
	runtime.HandleLine(`{"type":"agent_end","messages":[],"willRetry":false}`)
	answer(runtime, expect(t, input, "get_state"), true, `{"sessionId":"s1"}`)
	if !runtime.Completed() {
		t.Fatal("the turn did not complete")
	}
}

func TestATurnSendsItsImagesInThePrompt(t *testing.T) {
	input := &lineInput{lines: make(chan string, 8)}
	runtime := NewRuntime(input, RuntimeCallbacks{})
	if err := runtime.Start(TurnStart{Prompt: "What is in it?", Images: []providers.Image{{MediaType: "image/png", Data: "cG5n"}}}); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	line := <-input.lines
	var prompt struct {
		Type    string    `json:"type"`
		Message string    `json:"message"`
		Images  []piImage `json:"images"`
	}
	if err := json.Unmarshal([]byte(line), &prompt); err != nil {
		t.Fatal(err)
	}
	want := piImage{Type: "image", Data: "cG5n", MimeType: "image/png"}
	if prompt.Type != "prompt" || prompt.Message != "What is in it?" || len(prompt.Images) != 1 || prompt.Images[0] != want {
		t.Fatalf("prompt = %s, want the text with one ImageContent", line)
	}
	if strings.Contains(<-sendLine(t, "No image."), `"images"`) {
		t.Fatal("a prompt without images sends an images field")
	}
}

func sendLine(t *testing.T, text string) <-chan string {
	t.Helper()
	input := &lineInput{lines: make(chan string, 1)}
	if err := NewRuntime(input, RuntimeCallbacks{}).Send(context.Background(), text); err != nil {
		t.Fatalf("Send() error = %v", err)
	}
	return input.lines
}

func TestATurnForksAndReadsTheEntriesAroundItsPrompt(t *testing.T) {
	runtime, input, failed := startTurn(t, TurnStart{Prompt: "Try again.", ForkBefore: "u2", ReadEntries: true})

	fork := expect(t, input, "fork")
	if fork.EntryID != "u2" {
		t.Fatalf("fork = %+v, want the entry u2", fork)
	}
	// A steer arriving during startup waits until the initial prompt is written,
	// so it neither fails nor overtakes the prompt.
	steerDone := make(chan error, 1)
	go func() { steerDone <- runtime.Steer(context.Background(), "Also this.") }()
	select {
	case err := <-steerDone:
		t.Fatalf("Steer() returned before the initial prompt: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	answer(runtime, fork, true, `{"text":"Try again.","cancelled":false}`)
	answer(runtime, expect(t, input, "get_entries"), true, `{"entries":[],"leafId":"a1"}`)
	prompt := expect(t, input, "prompt")
	if prompt.Message != "Try again." {
		t.Fatalf("prompt = %+v", prompt)
	}
	steerCmd := expect(t, input, "prompt")
	if steerCmd.Message != "Also this." || steerCmd.StreamingBehavior != "steer" {
		t.Fatalf("steer = %+v, want steered prompt after initial prompt", steerCmd)
	}
	answer(runtime, steerCmd, true, `{"disposition":"steered"}`)
	select {
	case err := <-steerDone:
		if err != nil {
			t.Fatalf("Steer() error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Steer() did not return")
	}
	answer(runtime, prompt, true, `{"disposition":"started"}`)
	runtime.HandleLine(`{"type":"agent_end","messages":[],"willRetry":false}`)

	end := expect(t, input, "get_entries")
	if end.Since != "a1" {
		t.Fatalf("read at the end = %+v, want the entries since a1", end)
	}
	answer(runtime, end, true, `{"entries":[],"leafId":"a3"}`)
	answer(runtime, expect(t, input, "get_state"), true, `{"sessionId":"fork-1"}`)
	if !runtime.Completed() {
		t.Fatal("the turn did not complete")
	}
	if errs := failed.list(); len(errs) != 0 {
		t.Fatalf("the turn failed: %v", errs)
	}
}

func TestAFailedReadOfTheEntriesDoesNotFailTheTurn(t *testing.T) {
	t.Run("before the prompt", func(t *testing.T) {
		runtime, input, failed := startTurn(t, TurnStart{Prompt: "Go.", ReadEntries: true})
		answer(runtime, expect(t, input, "get_entries"), false, `null`)
		answer(runtime, expect(t, input, "prompt"), true, `{}`)
		// Without the first read, the end has nothing to compare with.
		settle(t, runtime, input)
		if errs := failed.list(); len(errs) != 0 {
			t.Fatalf("the turn failed: %v", errs)
		}
	})
	t.Run("at the end", func(t *testing.T) {
		runtime, input, failed := startTurn(t, TurnStart{Prompt: "Go.", ReadEntries: true})
		answer(runtime, expect(t, input, "get_entries"), true, `{"entries":[],"leafId":"a1"}`)
		answer(runtime, expect(t, input, "prompt"), true, `{}`)
		runtime.HandleLine(`{"type":"agent_end","messages":[],"willRetry":false}`)
		answer(runtime, expect(t, input, "get_entries"), false, `null`)
		answer(runtime, expect(t, input, "get_state"), true, `{"sessionId":"s1"}`)
		if !runtime.Completed() {
			t.Fatal("the turn did not complete")
		}
		if errs := failed.list(); len(errs) != 0 {
			t.Fatalf("the turn failed: %v", errs)
		}
	})
}

func TestAForkThatDoesNotHappenFailsTheTurn(t *testing.T) {
	for name, response := range map[string]struct {
		success bool
		data    string
		want    string
	}{
		"refused":  {false, `null`, "pi rpc fork"},
		"canceled": {true, `{"cancelled":true}`, "an extension canceled the fork"},
	} {
		t.Run(name, func(t *testing.T) {
			runtime, input, failed := startTurn(t, TurnStart{Prompt: "Go.", ForkBefore: "u1"})
			answer(runtime, expect(t, input, "fork"), response.success, response.data)
			errs := failed.list()
			if len(errs) != 1 || !strings.Contains(errs[0].Error(), response.want) {
				t.Fatalf("errors = %v, want %q", errs, response.want)
			}
			select {
			case line := <-input.lines:
				t.Fatalf("a3 sent %s after the failed fork", line)
			default:
			}
		})
	}
}
