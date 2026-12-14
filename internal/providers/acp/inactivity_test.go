package acp

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSilentOpenPromptFailsAfterInactivityTimeout(t *testing.T) {
	stdin := &channelWriter{lines: make(chan string, 64)}
	done := make(chan Completion, 1)
	errCh := make(chan error, 1)
	var (
		mu         sync.Mutex
		activities []Activity
	)
	runtime := NewRuntime(stdin, Config{
		Agent:                   "antigravity",
		Workdir:                 "/work",
		Prompt:                  "run check",
		PromptInactivityTimeout: 80 * time.Millisecond,
	}, Callbacks{
		Activity: func(activity Activity) {
			mu.Lock()
			activities = append(activities, activity)
			mu.Unlock()
		},
		Complete: func(completion Completion) { done <- completion },
		Error:    func(err error) { errCh <- err },
	})
	agent := &openCodeAgent{runtime: runtime, prompts: make(chan json.RawMessage, 4)}
	go agent.run(t, stdin.lines)
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	if err := runtime.FinishInput(); err != nil {
		t.Fatal(err)
	}

	_ = receive(t, agent.prompts, "prompt")
	// A hung command leaves an activity running and stops sending updates.
	runtime.HandleLine(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses_new","update":{"sessionUpdate":"tool_call","toolCallId":"cmd-1","title":"pnpm run check","kind":"execute","status":"in_progress"}}}`)

	completion := receive(t, done, "inactivity failure")
	if completion.Status != "failed" {
		t.Fatalf("status = %q, want failed", completion.Status)
	}
	if completion.Err == nil || !strings.Contains(completion.Err.Error(), "sent no updates for 80ms") {
		t.Fatalf("completion err = %v, want inactivity message", completion.Err)
	}
	if gotErr := receive(t, errCh, "error callback"); gotErr == nil || !strings.Contains(gotErr.Error(), "sent no updates for 80ms") {
		t.Fatalf("error callback = %v, want inactivity message", gotErr)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(activities) < 2 || activities[len(activities)-1].ID != "cmd-1" || activities[len(activities)-1].Status != "failed" {
		t.Fatalf("activities = %+v, want cmd-1 terminalized as failed", activities)
	}
}

func TestAgentUpdatesExtendPromptInactivityTimeout(t *testing.T) {
	runtime, agent, done := startOpenCode(t, Config{
		PromptInactivityTimeout: 120 * time.Millisecond,
	})
	promptID := receive(t, agent.prompts, "prompt")

	// Stream updates and out-of-band progress past the 120ms timeout.
	for i := range 4 {
		time.Sleep(50 * time.Millisecond)
		if i%2 == 0 {
			runtime.HandleLine(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses_new","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"working"}}}}`)
		} else {
			runtime.NoteProgress()
		}
	}

	select {
	case completion := <-done:
		t.Fatalf("prompt settled early while active: %+v", completion)
	default:
	}

	agent.reply(promptID, `{"stopReason":"end_turn"}`)
	if completion := receive(t, done, "completion"); completion.Status != "completed" {
		t.Fatalf("completion = %+v, want completed", completion)
	}
}

func TestSilentSteerDuringSettleFailsAfterInactivityTimeout(t *testing.T) {
	runtime, agent, done := startOpenCode(t, Config{
		PromptInactivityTimeout: 80 * time.Millisecond,
	})
	promptID := receive(t, agent.prompts, "prompt")

	if err := runtime.Steer(t.Context(), "follow up"); err != nil {
		t.Fatalf("Steer() error = %v", err)
	}
	_ = receive(t, agent.prompts, "steer prompt")

	// Primary prompt settles while the steer prompt stays open and silent.
	agent.reply(promptID, `{"stopReason":"end_turn"}`)

	completion := receive(t, done, "silent steer inactivity failure")
	if completion.Status != "failed" {
		t.Fatalf("status = %q, want failed", completion.Status)
	}
	if completion.Err == nil || !strings.Contains(completion.Err.Error(), "sent no updates for 80ms") {
		t.Fatalf("completion err = %v, want inactivity message", completion.Err)
	}
}

func TestPendingPermissionPausesPromptInactivityTimeout(t *testing.T) {
	stdin := &channelWriter{lines: make(chan string, 64)}
	done := make(chan Completion, 1)
	interactions := make(chan Interaction, 1)
	runtime := NewRuntime(stdin, Config{
		Agent:                   "antigravity",
		Workdir:                 "/work",
		Prompt:                  "run tool",
		PromptInactivityTimeout: 80 * time.Millisecond,
	}, Callbacks{
		Interaction: func(interaction Interaction) { interactions <- interaction },
		Complete:    func(completion Completion) { done <- completion },
	})
	agent := &openCodeAgent{runtime: runtime, prompts: make(chan json.RawMessage, 4)}
	go agent.run(t, stdin.lines)
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	if err := runtime.FinishInput(); err != nil {
		t.Fatal(err)
	}

	promptID := receive(t, agent.prompts, "prompt")
	runtime.HandleLine(`{"jsonrpc":"2.0","id":77,"method":"session/request_permission","params":{"sessionId":"ses_new","toolCall":{"toolCallId":"perm-1","title":"Run command","kind":"execute"},"options":[{"optionId":"allow","name":"Allow","kind":"allow_once"}]}}`)

	interaction := receive(t, interactions, "permission interaction")
	// Wait longer than 2x PromptInactivityTimeout while waiting for the user.
	time.Sleep(200 * time.Millisecond)
	select {
	case completion := <-done:
		t.Fatalf("prompt failed while waiting for permission: %+v", completion)
	default:
	}

	if err := interaction.Respond(t.Context(), Response{ChoiceIDs: []string{"allow"}}); err != nil {
		t.Fatalf("Respond() error = %v", err)
	}
	agent.reply(promptID, `{"stopReason":"end_turn"}`)
	if completion := receive(t, done, "completion"); completion.Status != "completed" {
		t.Fatalf("completion = %+v, want completed", completion)
	}
}

func TestFormatInactivityDuration(t *testing.T) {
	cases := []struct {
		name string
		in   time.Duration
		want string
	}{
		{name: "one minute", in: time.Minute, want: "1 minute"},
		{name: "fifteen minutes", in: 15 * time.Minute, want: "15 minutes"},
		{name: "sub-minute", in: 45 * time.Second, want: "45s"},
		{name: "mixed minutes and seconds", in: 90 * time.Second, want: "1m30s"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatInactivityDuration(tc.in); got != tc.want {
				t.Fatalf("formatInactivityDuration(%v) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
