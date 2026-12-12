package acp

// Grafana-local patch tests; not in upstream github.com/grafana/a3.

import (
	"encoding/json"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/grafana/a3/internal/providers"
)

// questionAgent plays one ACP agent: it opens session s1 and hands each
// prompt to onPrompt, which sends what the agent sends for it. Every
// message the client writes is kept.
type questionAgent struct {
	t        *testing.T
	runtime  *Runtime
	onPrompt func(agent *questionAgent, id json.RawMessage, prompt string)

	mu      sync.Mutex
	written []scriptedMessage
	prompts []string
	replies map[string]chan json.RawMessage
}

func (a *questionAgent) send(line string) { a.runtime.HandleLine(line) }

func (a *questionAgent) update(update string) {
	a.send(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s1","update":` + update + `}}`)
}

func (a *questionAgent) endPrompt(id json.RawMessage) {
	a.send(`{"jsonrpc":"2.0","id":` + string(id) + `,"result":{"stopReason":"end_turn"}}`)
}

// reply waits for the client's response to the agent's request id.
func (a *questionAgent) reply(id string) json.RawMessage {
	a.mu.Lock()
	ch, ok := a.replies[id]
	if !ok {
		ch = make(chan json.RawMessage, 1)
		a.replies[id] = ch
	}
	a.mu.Unlock()
	select {
	case line := <-ch:
		return line
	case <-time.After(5 * time.Second):
		a.t.Errorf("no reply to request %s", id)
		return nil
	}
}

func (a *questionAgent) run(lines <-chan string) {
	for line := range lines {
		var message scriptedMessage
		if err := json.Unmarshal([]byte(line), &message); err != nil {
			a.t.Errorf("decode %q: %v", line, err)
			return
		}
		a.mu.Lock()
		a.written = append(a.written, message)
		a.mu.Unlock()
		switch message.Method {
		case "initialize":
			a.send(`{"jsonrpc":"2.0","id":` + string(message.ID) + `,"result":{"protocolVersion":1,"agentCapabilities":{}}}`)
		case "session/new":
			a.send(`{"jsonrpc":"2.0","id":` + string(message.ID) + `,"result":{"sessionId":"s1"}}`)
		case "session/prompt":
			var params struct {
				Prompt []struct {
					Text string `json:"text"`
				} `json:"prompt"`
			}
			_ = json.Unmarshal(message.Params, &params)
			a.mu.Lock()
			a.prompts = append(a.prompts, params.Prompt[0].Text)
			a.mu.Unlock()
			go a.onPrompt(a, message.ID, params.Prompt[0].Text)
		case "":
			a.mu.Lock()
			ch, ok := a.replies[string(message.ID)]
			if !ok {
				ch = make(chan json.RawMessage, 1)
				a.replies[string(message.ID)] = ch
			}
			a.mu.Unlock()
			ch <- json.RawMessage(line)
		}
	}
}

type questionRun struct {
	agent        *questionAgent
	runtime      *Runtime
	interactions chan Interaction
	done         chan Completion

	mu    sync.Mutex
	text  []string
	tools map[string]string
}

func startQuestionRun(t *testing.T, config Config, onPrompt func(*questionAgent, json.RawMessage, string)) *questionRun {
	t.Helper()
	stdin := &channelWriter{lines: make(chan string, 64)}
	run := &questionRun{interactions: make(chan Interaction, 4), done: make(chan Completion, 1), tools: map[string]string{}}
	run.runtime = NewRuntime(stdin, config, Callbacks{
		Text: func(event Text) {
			run.mu.Lock()
			run.text = append(run.text, event.Delta)
			run.mu.Unlock()
		},
		Activity: func(event Activity) {
			run.mu.Lock()
			run.tools[event.ID] = event.Tool
			run.mu.Unlock()
		},
		Interaction: func(event Interaction) { run.interactions <- event },
		Complete:    func(completion Completion) { run.done <- completion },
	})
	run.agent = &questionAgent{t: t, runtime: run.runtime, onPrompt: onPrompt, replies: map[string]chan json.RawMessage{}}
	go run.agent.run(stdin.lines)
	if err := run.runtime.Start(); err != nil {
		t.Fatal(err)
	}
	if err := run.runtime.FinishInput(); err != nil {
		t.Fatal(err)
	}
	return run
}

func (r *questionRun) interaction(t *testing.T) Interaction {
	t.Helper()
	select {
	case interaction := <-r.interactions:
		return interaction
	case completion := <-r.done:
		t.Fatalf("the run settled with %+v before it asked", completion)
	case <-time.After(5 * time.Second):
		t.Fatal("no question was asked")
	}
	return Interaction{}
}

func (r *questionRun) completion(t *testing.T) Completion {
	t.Helper()
	select {
	case completion := <-r.done:
		return completion
	case <-time.After(5 * time.Second):
		t.Fatal("the run did not settle")
		return Completion{}
	}
}

// The request is the one Cursor 2026.09.10 sends from
// src/acp/interaction-handlers/ask-question-handler.ts.
const cursorQuestions = `{"jsonrpc":"2.0","id":7,"method":"cursor/ask_question","params":{"toolCallId":"tool_q","title":"Order",` +
	`"questions":[{"id":"drink","prompt":"Which drink?","options":[{"id":"t","label":"Tea"},{"id":"c","label":"Coffee"}],"allowMultiple":false},` +
	`{"id":"snacks","prompt":"Which snacks?","options":[{"id":"n","label":"Nuts"},{"id":"f","label":"Fruit"}],"allowMultiple":true}]}}`

func TestCursorAskQuestionIsAQuestionInteraction(t *testing.T) {
	tests := []struct {
		name     string
		response Response
		want     string
	}{
		{
			name: "answered",
			response: Response{Answers: map[string]providers.QuestionAnswer{
				"drink": {Selected: []string{"Coffee"}}, "snacks": {Selected: []string{"Fruit", "Nuts"}},
			}},
			want: `{"outcome":{"answers":[{"questionId":"drink","selectedOptionIds":["c"]},{"questionId":"snacks","selectedOptionIds":["f","n"]}],"outcome":"answered"}}`,
		},
		{
			name:     "skipped",
			response: Response{Cancel: true},
			want:     `{"outcome":{"outcome":"skipped","reason":"The user skipped the questions."}}`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			run := startQuestionRun(t, Config{Agent: "cursor", Prompt: "ask"}, func(agent *questionAgent, id json.RawMessage, _ string) {
				agent.send(cursorQuestions)
				agent.reply("7")
				agent.endPrompt(id)
			})
			interaction := run.interaction(t)
			want := []providers.Question{
				{ID: "drink", Text: "Which drink?", Options: []providers.QuestionOption{{Label: "Tea"}, {Label: "Coffee"}}},
				{ID: "snacks", Text: "Which snacks?", Options: []providers.QuestionOption{{Label: "Nuts"}, {Label: "Fruit"}}, MultiSelect: true},
			}
			if interaction.Kind != "question" || interaction.ID != "tool_q" || interaction.Title != "Order" || !reflect.DeepEqual(interaction.Questions, want) {
				t.Fatalf("interaction = %+v", interaction)
			}
			if err := interaction.Respond(t.Context(), Response{Answers: map[string]providers.QuestionAnswer{"drink": {Text: "Milk"}, "snacks": {Selected: []string{"Nuts"}}}}); err == nil {
				t.Fatal("an own answer was accepted, but Cursor takes none")
			}
			if err := interaction.Respond(t.Context(), test.response); err != nil {
				t.Fatalf("Respond() error = %v", err)
			}
			if completion := run.completion(t); completion.Status != "completed" {
				t.Fatalf("completion = %+v", completion)
			}
			var reply struct {
				Result json.RawMessage `json:"result"`
			}
			for _, message := range run.agent.written {
				if string(message.ID) == "7" {
					reply.Result = message.Result
				}
			}
			if string(reply.Result) != test.want {
				t.Fatalf("result = %s, want %s", reply.Result, test.want)
			}
		})
	}
}

// The updates are trimmed from an Antigravity 1.5.12 turn: the call goes
// pending, the agent writes the question as its reply and ends the prompt;
// the next prompt answers it.
func TestAntigravityPendingQuestionIsAnsweredByTheNextPrompt(t *testing.T) {
	const call = `"toolCallId":"call_q","kind":"other","title":"Run ask_question","rawInput":{"questions":[` +
		`{"is_multi_select":false,"options":["Tea","Coffee","Water"],"question":"Which drink would you like?"}]}`
	run := startQuestionRun(t, Config{
		Agent: "antigravity", Prompt: "ask",
		PendingQuestionTool: &PendingQuestionTool{Name: "ask_question", Title: "Run ask_question"},
	}, func(agent *questionAgent, id json.RawMessage, prompt string) {
		if prompt == "ask" {
			agent.update(`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"Let me ask."}}`)
			agent.update(`{"sessionUpdate":"tool_call",` + call + `,"status":"in_progress"}`)
			agent.update(`{"sessionUpdate":"tool_call_update",` + call + `,"status":"pending"}`)
			agent.update(`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"Which drink would you like?\n- [1] Tea"}}`)
			agent.endPrompt(id)
			return
		}
		agent.update(`{"sessionUpdate":"tool_call_update",` + call + `,"status":"completed"}`)
		agent.update(`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"Coffee"}}`)
		agent.endPrompt(id)
	})

	interaction := run.interaction(t)
	want := []providers.Question{{
		ID: "q1", Text: "Which drink would you like?", AllowText: true,
		Options: []providers.QuestionOption{{Label: "Tea"}, {Label: "Coffee"}, {Label: "Water"}},
	}}
	if interaction.Kind != "question" || interaction.ID != "call_q" || !reflect.DeepEqual(interaction.Questions, want) {
		t.Fatalf("interaction = %+v", interaction)
	}
	select {
	case completion := <-run.done:
		t.Fatalf("the run settled with %+v before the answer", completion)
	case <-time.After(50 * time.Millisecond):
	}
	if err := interaction.Respond(t.Context(), Response{Answers: map[string]providers.QuestionAnswer{"q1": {Selected: []string{"Coffee"}}}}); err != nil {
		t.Fatalf("Respond() error = %v", err)
	}
	if completion := run.completion(t); completion.Status != "completed" || completion.Err != nil {
		t.Fatalf("completion = %+v", completion)
	}
	if want := []string{"ask", "Q: Which drink would you like?\nA: Coffee"}; !reflect.DeepEqual(run.agent.prompts, want) {
		t.Errorf("prompts = %q, want %q", run.agent.prompts, want)
	}
	if got := strings.Join(run.text, ""); got != "Let me ask.Coffee" {
		t.Errorf("text = %q, want the question left out of the reply", got)
	}
	if run.tools["call_q"] != "ask_question" {
		t.Errorf("activity tool = %q, want ask_question", run.tools["call_q"])
	}
}

func TestStopEndsAPendingQuestion(t *testing.T) {
	run := startQuestionRun(t, Config{
		Agent: "antigravity", Prompt: "ask",
		PendingQuestionTool: &PendingQuestionTool{Name: "ask_question", Title: "Run ask_question"},
	}, func(agent *questionAgent, id json.RawMessage, _ string) {
		agent.update(`{"sessionUpdate":"tool_call","toolCallId":"call_q","title":"Run ask_question","status":"pending",` +
			`"rawInput":{"questions":[{"options":["Tea","Coffee"],"question":"Which drink?"}]}}`)
		agent.endPrompt(id)
	})
	interaction := run.interaction(t)
	if err := run.runtime.Stop(); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	if completion := run.completion(t); completion.Status != "stopped" {
		t.Fatalf("completion = %+v", completion)
	}
	select {
	case <-interaction.Canceled:
	default:
		t.Fatal("the question is still open after the run stopped")
	}
}
