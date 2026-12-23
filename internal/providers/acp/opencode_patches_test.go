package acp

// Grafana-local patch tests; not in upstream github.com/grafana/a3.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// openCodeOptions are the session options OpenCode 1.19 reports: no modes,
// and its agents as a select option of category mode.
const openCodeOptions = `"configOptions":[` +
	`{"type":"select","id":"model","name":"Model","category":"model","currentValue":"opencode/pickle","options":[{"value":"opencode/pickle","name":"Pickle"}]},` +
	`{"type":"select","id":"effort","name":"Effort","category":"thought_level","currentValue":"low","options":[{"value":"low","name":"Low"},{"value":"high","name":"High"}]},` +
	`{"type":"select","id":"mode","name":"Mode","category":"mode","currentValue":"build","options":[{"value":"build","name":"build"},{"value":"plan","name":"plan"}]}]`

// openCodeAgent answers like `opencode acp`. Each prompt waits for the test
// to answer it through answer.
type openCodeAgent struct {
	runtime *Runtime
	mu      sync.Mutex
	calls   []scriptedMessage
	prompts chan json.RawMessage
	// sessionGate, when set, holds the session/new answer until it closes.
	sessionGate chan struct{}
}

func (a *openCodeAgent) reply(id json.RawMessage, result string) {
	a.runtime.HandleLine(`{"jsonrpc":"2.0","id":` + string(id) + `,"result":` + result + `}`)
}

func (a *openCodeAgent) run(t *testing.T, lines <-chan string) {
	t.Helper()
	for line := range lines {
		var message scriptedMessage
		if err := json.Unmarshal([]byte(line), &message); err != nil {
			t.Errorf("decode %q: %v", line, err)
			return
		}
		a.mu.Lock()
		a.calls = append(a.calls, message)
		a.mu.Unlock()
		switch message.Method {
		case "initialize":
			a.reply(message.ID, `{"protocolVersion":1,"agentCapabilities":{"loadSession":true,"promptCapabilities":{"image":true}}}`)
		case "session/new":
			if a.sessionGate != nil {
				<-a.sessionGate
			}
			a.reply(message.ID, `{"sessionId":"ses_new",`+openCodeOptions+`}`)
		case "session/load":
			a.reply(message.ID, `{`+openCodeOptions+`}`)
		case "session/set_mode", "session/set_config_option":
			a.reply(message.ID, `{}`)
		case "session/prompt":
			a.prompts <- message.ID
		}
	}
}

// sent returns the params of each call of method, in order.
func (a *openCodeAgent) sent(method string) []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var params []string
	for _, call := range a.calls {
		if call.Method == method {
			params = append(params, string(call.Params))
		}
	}
	return params
}

func startOpenCode(t *testing.T, config Config) (*Runtime, *openCodeAgent, <-chan Completion) {
	t.Helper()
	return startOpenCodeAgent(t, config, &openCodeAgent{})
}

func startOpenCodeAgent(t *testing.T, config Config, agent *openCodeAgent) (*Runtime, *openCodeAgent, <-chan Completion) {
	t.Helper()
	stdin := &channelWriter{lines: make(chan string, 64)}
	done := make(chan Completion, 1)
	config.Agent, config.Workdir = "opencode", "/work"
	if config.Prompt == "" {
		config.Prompt = "hello"
	}
	runtime := NewRuntime(stdin, config, Callbacks{Complete: func(completion Completion) { done <- completion }})
	agent.runtime, agent.prompts = runtime, make(chan json.RawMessage, 4)
	go agent.run(t, stdin.lines)
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	if err := runtime.FinishInput(); err != nil {
		t.Fatal(err)
	}
	return runtime, agent, done
}

func receive[T any](t *testing.T, values <-chan T, what string) T {
	t.Helper()
	select {
	case value := <-values:
		return value
	case <-time.After(5 * time.Second):
		t.Fatalf("no %s", what)
		var zero T
		return zero
	}
}

func TestModeFromTheModeOptionOfAnAgentWithoutModes(t *testing.T) {
	_, agent, done := startOpenCode(t, Config{Mode: "plan"})
	agent.reply(receive(t, agent.prompts, "prompt"), `{"stopReason":"end_turn"}`)
	if completion := receive(t, done, "completion"); completion.Status != "completed" {
		t.Fatalf("completion = %+v", completion)
	}
	if modes := agent.sent("session/set_mode"); len(modes) != 1 || !strings.Contains(modes[0], `"modeId":"plan"`) {
		t.Fatalf("session/set_mode params = %v, want plan", modes)
	}
}

func TestUnofferedModeStillFailsWithoutModes(t *testing.T) {
	_, _, done := startOpenCode(t, Config{Mode: "yolo"})
	completion := receive(t, done, "completion")
	if completion.Status != "failed" || completion.Err == nil || !strings.Contains(completion.Err.Error(), `cannot select mode "yolo"`) {
		t.Fatalf("completion = %+v", completion)
	}
}

func TestThoughtLevelIfOfferedKeepsTheModelLevel(t *testing.T) {
	for level, want := range map[string]string{"high": `"value":"high"`, "xhigh": ""} {
		t.Run(level, func(t *testing.T) {
			_, agent, done := startOpenCode(t, Config{ThoughtLevel: level, ThoughtLevelIfOffered: true})
			agent.reply(receive(t, agent.prompts, "prompt"), `{"stopReason":"end_turn"}`)
			if completion := receive(t, done, "completion"); completion.Status != "completed" {
				t.Fatalf("completion = %+v", completion)
			}
			calls := agent.sent("session/set_config_option")
			if want == "" {
				if len(calls) != 0 {
					t.Fatalf("a level the model does not offer was sent: %v", calls)
				}
				return
			}
			if len(calls) != 1 || !strings.Contains(calls[0], `"configId":"effort"`) || !strings.Contains(calls[0], want) {
				t.Fatalf("set_config_option calls = %v", calls)
			}
		})
	}
}

func TestRewindSessionLoadsTheSessionItReturns(t *testing.T) {
	var rewound string
	_, agent, done := startOpenCode(t, Config{Session: "ses_old", RewindSession: func(_ context.Context, session string) (string, error) {
		rewound = session
		return "ses_fork", nil
	}})
	agent.reply(receive(t, agent.prompts, "prompt"), `{"stopReason":"end_turn"}`)
	if completion := receive(t, done, "completion"); completion.Status != "completed" {
		t.Fatalf("completion = %+v", completion)
	}
	loads := agent.sent("session/load")
	if rewound != "ses_old" || len(loads) != 1 || !strings.Contains(loads[0], `"sessionId":"ses_fork"`) {
		t.Fatalf("rewound %q, session/load %v; want the fork loaded", rewound, loads)
	}
	if prompts := agent.sent("session/prompt"); len(prompts) != 1 || !strings.Contains(prompts[0], `"sessionId":"ses_fork"`) {
		t.Fatalf("session/prompt %v, want the fork", prompts)
	}
}

func TestFailedRewindFailsTheRun(t *testing.T) {
	_, agent, done := startOpenCode(t, Config{Session: "ses_old", RewindSession: func(context.Context, string) (string, error) {
		return "", errors.New("no such message")
	}})
	completion := receive(t, done, "completion")
	if completion.Status != "failed" || completion.Err == nil || !strings.Contains(completion.Err.Error(), "rewind the opencode session: no such message") {
		t.Fatalf("completion = %+v", completion)
	}
	if loads := agent.sent("session/load"); len(loads) != 0 {
		t.Fatalf("the old session was loaded after a failed rewind: %v", loads)
	}
}

// waitForPromptSent waits until the runtime reports the active prompt sent.
func waitForPromptSent(t *testing.T, runtime *Runtime) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		runtime.mu.Lock()
		sent := runtime.promptSent
		runtime.mu.Unlock()
		if sent {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the prompt was not sent")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSteerJoinsTheRunningPrompt(t *testing.T) {
	runtime, agent, done := startOpenCode(t, Config{})
	first := receive(t, agent.prompts, "prompt")
	waitForPromptSent(t, runtime)
	if err := runtime.Steer(t.Context(), "also this"); err != nil {
		t.Fatal(err)
	}
	steer := receive(t, agent.prompts, "steer")
	prompts := agent.sent("session/prompt")
	if len(prompts) != 2 || !strings.Contains(prompts[1], `"text":"also this"`) || !strings.Contains(prompts[1], `"sessionId":"ses_new"`) {
		t.Fatalf("session/prompt calls = %v", prompts)
	}
	// OpenCode answers both prompts when the turn ends, the steer first.
	agent.reply(steer, `{"stopReason":"end_turn"}`)
	agent.reply(first, `{"stopReason":"end_turn"}`)
	if completion := receive(t, done, "completion"); completion.Status != "completed" || completion.Err != nil {
		t.Fatalf("completion = %+v", completion)
	}
}

// A steer that comes while the session starts joins the turn once its prompt
// reached the agent, and never overtakes it.
func TestSteerBeforeThePromptWaitsForIt(t *testing.T) {
	gate := make(chan struct{})
	runtime, agent, done := startOpenCodeAgent(t, Config{}, &openCodeAgent{sessionGate: gate})
	steered := make(chan error, 1)
	go func() { steered <- runtime.Steer(t.Context(), "also this") }()
	select {
	case err := <-steered:
		t.Fatalf("Steer() returned %v before the prompt reached the agent", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(gate)
	first := receive(t, agent.prompts, "prompt")
	if err := receive(t, steered, "steer result"); err != nil {
		t.Fatalf("Steer() = %v", err)
	}
	steer := receive(t, agent.prompts, "steer")
	prompts := agent.sent("session/prompt")
	if len(prompts) != 2 || !strings.Contains(prompts[0], `"text":"hello"`) || !strings.Contains(prompts[1], `"text":"also this"`) {
		t.Fatalf("session/prompt calls = %v, want the prompt, then the steer", prompts)
	}
	agent.reply(steer, `{"stopReason":"end_turn"}`)
	agent.reply(first, `{"stopReason":"end_turn"}`)
	if completion := receive(t, done, "completion"); completion.Status != "completed" || completion.Err != nil {
		t.Fatalf("completion = %+v", completion)
	}
}

// A steer that waits for the prompt ends when the run fails first.
func TestSteerBeforeThePromptEndsWithTheRun(t *testing.T) {
	gate := make(chan struct{})
	runtime, _, done := startOpenCodeAgent(t, Config{}, &openCodeAgent{sessionGate: gate})
	steered := make(chan error, 1)
	go func() { steered <- runtime.Steer(t.Context(), "also this") }()
	time.Sleep(50 * time.Millisecond)
	if err := runtime.Stop(); err != nil {
		t.Fatal(err)
	}
	if err := receive(t, steered, "steer result"); !errors.Is(err, ErrTurnSettled) {
		t.Fatalf("Steer() = %v, want ErrTurnSettled", err)
	}
	close(gate)
	receive(t, done, "completion")
}

func TestRunSettlesAfterALateSteer(t *testing.T) {
	runtime, agent, done := startOpenCode(t, Config{})
	first := receive(t, agent.prompts, "prompt")
	waitForPromptSent(t, runtime)
	if err := runtime.Steer(t.Context(), "also this"); err != nil {
		t.Fatal(err)
	}
	steer := receive(t, agent.prompts, "steer")
	// The steer reached OpenCode after the turn ended, so it runs as one more
	// turn and the first prompt is answered first.
	agent.reply(first, `{"stopReason":"end_turn"}`)
	select {
	case completion := <-done:
		t.Fatalf("the run settled before the steer was answered: %+v", completion)
	case <-time.After(100 * time.Millisecond):
	}
	agent.reply(steer, `{"stopReason":"end_turn"}`)
	if completion := receive(t, done, "completion"); completion.Status != "completed" {
		t.Fatalf("completion = %+v", completion)
	}
}

func TestSteerNeedsARunningPrompt(t *testing.T) {
	runtime, agent, done := startOpenCode(t, Config{})
	first := receive(t, agent.prompts, "prompt")
	waitForPromptSent(t, runtime)
	agent.reply(first, `{"stopReason":"end_turn"}`)
	receive(t, done, "completion")
	if err := runtime.Steer(t.Context(), "late"); !errors.Is(err, ErrTurnSettled) {
		t.Fatalf("Steer after the run = %v, want ErrTurnSettled", err)
	}
}

func TestPromptRunningOnlyWhileTheAgentWorksOnThePrompt(t *testing.T) {
	runtime, agent, done := startOpenCode(t, Config{})
	first := receive(t, agent.prompts, "prompt")
	waitForPromptSent(t, runtime)
	if !runtime.PromptRunning() {
		t.Fatal("PromptRunning() = false while the agent works on the prompt")
	}
	agent.reply(first, `{"stopReason":"end_turn"}`)
	receive(t, done, "completion")
	if runtime.PromptRunning() {
		t.Fatal("PromptRunning() = true after the run settled")
	}
}

func TestSteerDuringHoldAfterPromptIsAwaitedBeforeRunSettles(t *testing.T) {
	var holding atomic.Bool
	holding.Store(true)
	enteredHold := make(chan struct{})
	var enterOnce sync.Once
	runtime, agent, done := startOpenCode(t, Config{
		HoldAfterPrompt: func() bool {
			enterOnce.Do(func() { close(enteredHold) })
			return holding.Load()
		},
	})
	first := receive(t, agent.prompts, "prompt")
	waitForPromptSent(t, runtime)
	agent.reply(first, `{"stopReason":"end_turn"}`)
	<-enteredHold

	if err := runtime.Steer(t.Context(), "steered during hold"); err != nil {
		t.Fatalf("Steer during hold = %v", err)
	}
	steer := receive(t, agent.prompts, "steer")

	// The detached hold finishes before the steer prompt answers: the run
	// must wait for the steer instead of settling and dropping it.
	holding.Store(false)
	select {
	case completion := <-done:
		t.Fatalf("the run settled while a steer sent during the hold was still active: %+v", completion)
	case <-time.After(400 * time.Millisecond):
	}

	agent.reply(steer, `{"stopReason":"end_turn"}`)
	if completion := receive(t, done, "completion"); completion.Status != "completed" || completion.Err != nil {
		t.Fatalf("completion = %+v", completion)
	}
}

func TestSettlePromptWorkExitsOnCancelDuringActiveSteerAndHold(t *testing.T) {
	runtime, agent, done := startOpenCode(t, Config{
		HoldAfterPrompt: func() bool { return true },
	})
	first := receive(t, agent.prompts, "prompt")
	waitForPromptSent(t, runtime)

	if err := runtime.Steer(t.Context(), "in-flight steer"); err != nil {
		t.Fatalf("Steer = %v", err)
	}
	_ = receive(t, agent.prompts, "steer")

	agent.reply(first, `{"stopReason":"end_turn"}`)
	if err := runtime.Stop(); err != nil {
		t.Fatalf("Stop = %v", err)
	}
	receive(t, done, "completion")

	settled := make(chan struct{})
	go func() {
		defer close(settled)
		runtime.settlePromptWork(&requestWait{done: make(chan struct{})})
	}()
	select {
	case <-settled:
	case <-time.After(time.Second):
		t.Fatal("settlePromptWork spun after r.ctx was canceled while steer/hold remained active")
	}
}

func TestHoldAfterPromptWakesWhenSteerStarts(t *testing.T) {
	entered := make(chan struct{})
	var once sync.Once
	runtime := NewRuntime(&channelWriter{lines: make(chan string, 8)}, Config{
		HoldAfterPrompt: func() bool {
			once.Do(func() { close(entered) })
			return true
		},
	}, Callbacks{})
	t.Cleanup(runtime.cancel)
	runtime.sessionID, runtime.promptActive, runtime.promptSent = "session", true, true
	done := make(chan struct{})
	go func() {
		runtime.holdAfterPrompt(time.Now().Add(10 * time.Second))
		close(done)
	}()
	<-entered
	if err := runtime.Steer(t.Context(), "follow up"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("holdAfterPrompt did not wake when a steer started")
	}
}

func TestHoldAfterPromptReportsBackgroundOnlyAndClearsDuringSteer(t *testing.T) {
	var holding atomic.Bool
	holding.Store(true)
	bgEvents := make(chan struct{}, 4)

	stdin := &channelWriter{lines: make(chan string, 64)}
	done := make(chan Completion, 1)
	agent := &openCodeAgent{prompts: make(chan json.RawMessage, 8)}
	runtime := NewRuntime(stdin, Config{
		Agent:           "antigravity",
		Workdir:         "/work",
		Prompt:          "hello",
		HoldAfterPrompt: holding.Load,
	}, Callbacks{
		Complete:       func(completion Completion) { done <- completion },
		BackgroundOnly: func() { bgEvents <- struct{}{} },
	})
	agent.runtime = runtime
	go agent.run(t, stdin.lines)
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	if err := runtime.FinishInput(); err != nil {
		t.Fatal(err)
	}

	first := receive(t, agent.prompts, "prompt")
	waitForPromptSent(t, runtime)
	if runtime.BackgroundOnly() {
		t.Fatal("BackgroundOnly() = true while initial prompt is running")
	}

	// Ending the initial prompt while HoldAfterPrompt is true enters
	// background-only mode and notifies Callbacks.BackgroundOnly once.
	agent.reply(first, `{"stopReason":"end_turn"}`)
	receive(t, bgEvents, "first BackgroundOnly notification")
	if !runtime.BackgroundOnly() {
		t.Fatal("BackgroundOnly() = false while holding after prompt")
	}

	// Steering clears BackgroundOnly while the steered prompt runs.
	if err := runtime.Steer(t.Context(), "follow up"); err != nil {
		t.Fatalf("Steer = %v", err)
	}
	steer := receive(t, agent.prompts, "steer")
	if runtime.BackgroundOnly() {
		t.Fatal("BackgroundOnly() = true while steer is active")
	}

	// Answering the steer while detached work still runs re-enters
	// background-only mode and notifies again for the next queued message.
	agent.reply(steer, `{"stopReason":"end_turn"}`)
	receive(t, bgEvents, "second BackgroundOnly notification")
	if !runtime.BackgroundOnly() {
		t.Fatal("BackgroundOnly() = false after steer finished while hold remained active")
	}

	// Once detached work ends, the run settles and BackgroundOnly is false.
	holding.Store(false)
	if completion := receive(t, done, "completion"); completion.Status != "completed" || completion.Err != nil {
		t.Fatalf("completion = %+v", completion)
	}
	if runtime.BackgroundOnly() {
		t.Fatal("BackgroundOnly() = true after run settled")
	}
}

func TestHoldAfterPromptEmitsTextEndBeforeBackgroundOnly(t *testing.T) {
	var holding atomic.Bool
	holding.Store(true)
	events := make(chan string, 8)

	stdin := &channelWriter{lines: make(chan string, 64)}
	done := make(chan Completion, 1)
	agent := &openCodeAgent{prompts: make(chan json.RawMessage, 8)}
	runtime := NewRuntime(stdin, Config{
		Agent:           "antigravity",
		Workdir:         "/work",
		Prompt:          "hello",
		HoldAfterPrompt: holding.Load,
	}, Callbacks{
		Complete:       func(completion Completion) { done <- completion },
		TextEnd:        func() { events <- "text-end" },
		BackgroundOnly: func() { events <- "background-only" },
	})
	agent.runtime = runtime
	go agent.run(t, stdin.lines)
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	if err := runtime.FinishInput(); err != nil {
		t.Fatal(err)
	}

	first := receive(t, agent.prompts, "prompt")
	waitForPromptSent(t, runtime)
	agent.reply(first, `{"stopReason":"end_turn"}`)

	if got := receive(t, events, "first hold event"); got != "text-end" {
		t.Fatalf("first event = %q, want text-end before background-only", got)
	}
	if got := receive(t, events, "second hold event"); got != "background-only" {
		t.Fatalf("second event = %q, want background-only", got)
	}

	// Re-entering hold after a steer emits TextEnd again before BackgroundOnly.
	if err := runtime.Steer(t.Context(), "follow up"); err != nil {
		t.Fatalf("Steer = %v", err)
	}
	steer := receive(t, agent.prompts, "steer")
	agent.reply(steer, `{"stopReason":"end_turn"}`)
	if got := receive(t, events, "third hold event"); got != "text-end" {
		t.Fatalf("third event = %q, want text-end after steer", got)
	}
	if got := receive(t, events, "fourth hold event"); got != "background-only" {
		t.Fatalf("fourth event = %q, want background-only after steer", got)
	}

	holding.Store(false)
	if completion := receive(t, done, "completion"); completion.Status != "completed" || completion.Err != nil {
		t.Fatalf("completion = %+v", completion)
	}
}

func TestPromptWithoutHoldDoesNotEmitTextEnd(t *testing.T) {
	textEnded := make(chan struct{}, 1)
	stdin := &channelWriter{lines: make(chan string, 64)}
	done := make(chan Completion, 1)
	agent := &openCodeAgent{prompts: make(chan json.RawMessage, 8)}
	runtime := NewRuntime(stdin, Config{
		Agent:   "antigravity",
		Workdir: "/work",
		Prompt:  "hello",
	}, Callbacks{
		Complete: func(completion Completion) { done <- completion },
		TextEnd:  func() { textEnded <- struct{}{} },
	})
	agent.runtime = runtime
	go agent.run(t, stdin.lines)
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	if err := runtime.FinishInput(); err != nil {
		t.Fatal(err)
	}

	first := receive(t, agent.prompts, "prompt")
	waitForPromptSent(t, runtime)
	agent.reply(first, `{"stopReason":"end_turn"}`)
	if completion := receive(t, done, "completion"); completion.Status != "completed" || completion.Err != nil {
		t.Fatalf("completion = %+v", completion)
	}
	select {
	case <-textEnded:
		t.Fatal("TextEnd emitted for a prompt that did not enter holdAfterPrompt")
	default:
	}
}
