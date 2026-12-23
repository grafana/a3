package acp

// Grafana-local patch tests; not in upstream github.com/grafana/a3.

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"

	"github.com/grafana/a3/internal/providers"
)

// channelWriter delivers each JSON-RPC line the client writes.
type channelWriter struct {
	lines chan string
	once  sync.Once
}

func (w *channelWriter) Write(data []byte) (int, error) {
	for line := range strings.Lines(string(data)) {
		if strings.TrimSpace(line) != "" {
			w.lines <- line
		}
	}
	return len(data), nil
}

func (w *channelWriter) Close() error {
	w.once.Do(func() { close(w.lines) })
	return nil
}

type scriptedMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
}

// scriptedAgent answers like Antigravity 1.5: it advertises the system
// prompt extension, offers two modes and asks before the gateway tool runs.
type scriptedAgent struct {
	appendCapability bool
	imageCapability  bool
	// directoriesCapability advertises sessionCapabilities.additionalDirectories.
	directoriesCapability bool
	// loadCapability advertises loadSession, so a run with a session loads it.
	loadCapability bool
	// resumeCapability advertises sessionCapabilities.resume.
	resumeCapability bool
	// resumeFails makes session/resume return an RPC error.
	resumeFails   bool
	newSession    json.RawMessage
	loadSession   json.RawMessage
	resumeSession json.RawMessage
	setMode       json.RawMessage
	permission    json.RawMessage
	// permissionTitle overrides the default tool-call title in the permission prompt.
	permissionTitle string
	// permissionRawInput sets rawInput on the permission prompt tool call.
	permissionRawInput string
	// stopReason overrides the default "end_turn" stop reason.
	stopReason string
	// configCalls are the session/set_config_option params, in order.
	configCalls []json.RawMessage
	prompted    bool
	prompt      json.RawMessage
	// authRequired refuses session/new until authenticate succeeded.
	authRequired  bool
	authenticated []string
	// logoutCapability advertises agentCapabilities.auth.logout.
	logoutCapability bool
	loggedOut        bool
}

// thoughtLevels is a thought_level option as Antigravity 1.5 reports it.
func thoughtLevels(levels string) string {
	return `{"type":"select","id":"thought_level","name":"Thinking","category":"thought_level","currentValue":"medium","options":[` + levels + `]}`
}

const modelOption = `{"type":"select","id":"model","name":"Model","category":"model","currentValue":"carbon",` +
	`"options":[{"value":"carbon","name":"Carbon"},{"value":"neon","name":"Neon"}]}`

func (a *scriptedAgent) run(t *testing.T, runtime *Runtime, lines <-chan string) {
	t.Helper()
	reply := func(id json.RawMessage, result string) {
		runtime.HandleLine(`{"jsonrpc":"2.0","id":` + string(id) + `,"result":` + result + `}`)
	}
	var promptID json.RawMessage
	for line := range lines {
		var message scriptedMessage
		if err := json.Unmarshal([]byte(line), &message); err != nil {
			t.Errorf("decode %q: %v", line, err)
			return
		}
		switch message.Method {
		case "initialize":
			meta := `{}`
			if a.appendCapability {
				meta = `{"antigravity":{"systemPrompt":{"append":true}}}`
			}
			prompts := `{}`
			if a.imageCapability {
				prompts = `{"image":true}`
			}
			var sessionCapParts []string
			if a.directoriesCapability {
				sessionCapParts = append(sessionCapParts, `"additionalDirectories":{}`)
			}
			if a.resumeCapability {
				sessionCapParts = append(sessionCapParts, `"resume":{}`)
			}
			sessions := `{` + strings.Join(sessionCapParts, `,`) + `}`
			auth := `{}`
			if a.logoutCapability {
				auth = `{"logout":{}}`
			}
			reply(message.ID, `{"protocolVersion":1,"agentCapabilities":{"_meta":`+meta+`,"auth":`+auth+`,"promptCapabilities":`+prompts+
				`,"sessionCapabilities":`+sessions+`,"loadSession":`+strconv.FormatBool(a.loadCapability)+`},`+
				`"authMethods":[{"id":"oauth-personal","name":"Log in with Google"},{"id":"cursor_login","name":"Cursor"}]}`)
		case "authenticate":
			var params struct {
				MethodID string `json:"methodId"`
			}
			_ = json.Unmarshal(message.Params, &params)
			a.authenticated = append(a.authenticated, params.MethodID)
			reply(message.ID, `{}`)
		case "logout":
			a.loggedOut = true
			reply(message.ID, `{}`)
		case "session/new":
			if a.authRequired && len(a.authenticated) == 0 {
				runtime.HandleLine(`{"jsonrpc":"2.0","id":` + string(message.ID) + `,"error":{"code":-32000,"message":"Authentication required"}}`)
				continue
			}
			a.newSession = message.Params
			reply(message.ID, `{"sessionId":"s1","modes":{"currentModeId":"default","availableModes":[`+
				`{"id":"default","name":"Default"},{"id":"auto","name":"Auto"}]},"configOptions":[`+modelOption+`,`+
				thoughtLevels(`{"value":"low","name":"Low"},{"value":"medium","name":"Medium"},{"value":"high","name":"High"}`)+`]}`)
		case "session/load":
			a.loadSession = message.Params
			reply(message.ID, `{}`)
		case "session/resume":
			a.resumeSession = message.Params
			if a.resumeFails {
				runtime.HandleLine(`{"jsonrpc":"2.0","id":` + string(message.ID) + `,"error":{"code":-32002,"message":"session not found"}}`)
				continue
			}
			reply(message.ID, `{"modes":{"currentModeId":"default","availableModes":[`+
				`{"id":"default","name":"Default"},{"id":"auto","name":"Auto"}]},"configOptions":[`+modelOption+`,`+
				thoughtLevels(`{"value":"low","name":"Low"},{"value":"medium","name":"Medium"},{"value":"high","name":"High"}`)+`]}`)
		case "session/set_config_option":
			a.configCalls = append(a.configCalls, message.Params)
			// Neon also offers xhigh, as gemini-4-neon does.
			reply(message.ID, `{"configOptions":[`+modelOption+`,`+
				thoughtLevels(`{"value":"low","name":"Low"},{"value":"medium","name":"Medium"},{"value":"high","name":"High"},{"value":"xhigh","name":"Extra high"}`)+`]}`)
		case "session/set_mode":
			a.setMode = message.Params
			reply(message.ID, `{}`)
		case "session/prompt":
			a.prompted = true
			a.prompt = message.Params
			promptID = message.ID
			title := a.permissionTitle
			if title == "" {
				title = "Run mcp_srv_ping"
			}
			rawInputField := ""
			if a.permissionRawInput != "" {
				rawInputField = `,"rawInput":` + a.permissionRawInput
			}
			runtime.HandleLine(`{"jsonrpc":"2.0","id":"p1","method":"session/request_permission","params":{` +
				`"sessionId":"s1","toolCall":{"toolCallId":"c1","title":` + strconv.Quote(title) + `,"kind":"other"` + rawInputField + `},` +
				`"options":[{"optionId":"allow","name":"Allow","kind":"allow_once"},{"optionId":"deny","name":"Deny","kind":"reject_once"}]}}`)
		case "":
			if string(message.ID) == `"p1"` {
				a.permission = message.Result
				stopReason := a.stopReason
				if stopReason == "" {
					stopReason = "end_turn"
				}
				reply(promptID, `{"stopReason":`+strconv.Quote(stopReason)+`}`)
			}
		}
	}
}

func runScripted(t *testing.T, agent *scriptedAgent, config Config) (Completion, []Interaction) {
	t.Helper()
	completion, interactions, _ := runScriptedWithOptions(t, agent, config)
	return completion, interactions
}

func runScriptedWithOptions(t *testing.T, agent *scriptedAgent, config Config) (Completion, []Interaction, []SessionOptions) {
	t.Helper()
	stdin := &channelWriter{lines: make(chan string, 64)}
	var mu sync.Mutex
	var interactions []Interaction
	var described []SessionOptions
	done := make(chan Completion, 1)
	runtime := NewRuntime(stdin, config, Callbacks{
		SessionOptions: func(options SessionOptions) {
			mu.Lock()
			described = append(described, options)
			mu.Unlock()
		},
		Interaction: func(event Interaction) {
			mu.Lock()
			interactions = append(interactions, event)
			mu.Unlock()
			_ = event.Respond(t.Context(), Response{Cancel: true})
		},
		Complete: func(completion Completion) { done <- completion },
	})
	agentDone := make(chan struct{})
	go func() {
		defer close(agentDone)
		agent.run(t, runtime, stdin.lines)
	}()
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	if err := runtime.FinishInput(); err != nil {
		t.Fatal(err)
	}
	select {
	case completion := <-done:
		<-agentDone
		mu.Lock()
		defer mu.Unlock()
		return completion, interactions, described
	case <-time.After(5 * time.Second):
		t.Fatal("the run did not settle")
		return Completion{}, nil, nil
	}
}

func TestSessionModeSystemPromptAndPreapprovedTitles(t *testing.T) {
	agent := &scriptedAgent{appendCapability: true}
	completion, interactions := runScripted(t, agent, Config{
		Agent: "antigravity", Prompt: "hello", Workdir: "/work",
		Mode: "auto", SystemPromptAppend: "section", PreapprovedTitles: []string{"Run mcp_srv_ping"},
	})

	if completion.Status != "completed" || completion.Err != nil {
		t.Fatalf("completion = %+v", completion)
	}
	var newSession struct {
		Meta map[string]any `json:"_meta"`
	}
	if err := json.Unmarshal(agent.newSession, &newSession); err != nil {
		t.Fatal(err)
	}
	if got := appendsAntigravitySystemPromptValue(newSession.Meta); got != "section" {
		t.Errorf("session/new _meta append = %q, want %q", got, "section")
	}
	if !strings.Contains(string(agent.setMode), `"modeId":"auto"`) {
		t.Errorf("session/set_mode params = %s", agent.setMode)
	}
	if !strings.Contains(string(agent.permission), `"optionId":"allow"`) {
		t.Errorf("permission outcome = %s, want the allow option", agent.permission)
	}
	if len(interactions) != 0 {
		t.Errorf("a preapproved prompt was published: %+v", interactions)
	}
}

func TestDescribeReportsTheSessionOptionsWithoutAPrompt(t *testing.T) {
	agent := &scriptedAgent{}
	completion, _, described := runScriptedWithOptions(t, agent, Config{Agent: "cursor", Workdir: "/work", Model: "neon", Describe: true})

	if completion.Status != "completed" || completion.Err != nil {
		t.Fatalf("completion = %+v", completion)
	}
	if agent.prompted {
		t.Fatal("describe sent a prompt")
	}
	if len(described) != 1 {
		t.Fatalf("session options reported %d times, want once", len(described))
	}
	got := described[0]
	if names(got.Models) != "carbon neon" || names(got.Modes) != "default auto" || got.CurrentMode != "default" {
		t.Errorf("models %v, modes %v, current mode %q", got.Models, got.Modes, got.CurrentMode)
	}
	if names(got.ThoughtLevels) != "low medium high xhigh" {
		t.Errorf("thought levels = %v; want the levels of the selected model", got.ThoughtLevels)
	}
}

func names(choices []SessionChoice) string {
	ids := make([]string, 0, len(choices))
	for _, choice := range choices {
		ids = append(ids, choice.ID)
	}
	return strings.Join(ids, " ")
}

func TestThoughtLevelIsSetAfterTheModel(t *testing.T) {
	agent := &scriptedAgent{}
	completion, _ := runScripted(t, agent, Config{Agent: "antigravity", Prompt: "hello", Workdir: "/work", Model: "neon", ThoughtLevel: "xhigh"})

	if completion.Status != "completed" || completion.Err != nil {
		t.Fatalf("completion = %+v", completion)
	}
	var calls []string
	for _, params := range agent.configCalls {
		var call struct {
			ConfigID string `json:"configId"`
			Value    string `json:"value"`
		}
		if err := json.Unmarshal(params, &call); err != nil {
			t.Fatal(err)
		}
		calls = append(calls, call.ConfigID+"="+call.Value)
	}
	if strings.Join(calls, " ") != "model=neon thought_level=xhigh" {
		t.Fatalf("set_config_option calls = %v; want the model, then the level its options offer", calls)
	}
}

func TestOtherPermissionPromptsStillReachTheCaller(t *testing.T) {
	agent := &scriptedAgent{}
	_, interactions := runScripted(t, agent, Config{Agent: "antigravity", Prompt: "hello", Workdir: "/work"})

	if len(interactions) != 1 || interactions[0].Prompt != "Run mcp_srv_ping" {
		t.Fatalf("interactions = %+v", interactions)
	}
	if agent.setMode != nil {
		t.Errorf("no mode was requested, but set_mode was sent: %s", agent.setMode)
	}
}

func TestUnadvertisedFeaturesFailTheRun(t *testing.T) {
	tests := []struct {
		name   string
		config Config
		want   string
	}{
		{name: "system prompt append", config: Config{SystemPromptAppend: "section"}, want: "cannot append"},
		{name: "mode", config: Config{Mode: "yolo"}, want: `cannot select mode "yolo"`},
		{name: "thought level", config: Config{ThoughtLevel: "max"}, want: `cannot select thought level "max": this model offers low, medium, high`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			test.config.Agent, test.config.Prompt, test.config.Workdir = "antigravity", "hello", "/work"
			completion, _ := runScripted(t, &scriptedAgent{}, test.config)
			if completion.Status != "failed" || completion.Err == nil || !strings.Contains(completion.Err.Error(), test.want) {
				t.Fatalf("completion = %+v, want a failure with %q", completion, test.want)
			}
		})
	}
}

func TestSessionsOpenWithTheAdditionalDirectories(t *testing.T) {
	for name, test := range map[string]struct {
		session string
		sent    func(*scriptedAgent) json.RawMessage
	}{
		"session/new":  {sent: func(agent *scriptedAgent) json.RawMessage { return agent.newSession }},
		"session/load": {session: "s0", sent: func(agent *scriptedAgent) json.RawMessage { return agent.loadSession }},
	} {
		t.Run(name, func(t *testing.T) {
			agent := &scriptedAgent{directoriesCapability: true, loadCapability: true}
			completion, _ := runScripted(t, agent, Config{
				Agent: "antigravity", Prompt: "hello", Workdir: "/work", Session: test.session,
				AdditionalDirectories: []string{"/chat/attachments"},
			})

			if completion.Status != "completed" || completion.Err != nil {
				t.Fatalf("completion = %+v", completion)
			}
			var params struct {
				AdditionalDirectories []string `json:"additionalDirectories"`
			}
			if err := json.Unmarshal(test.sent(agent), &params); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(params.AdditionalDirectories, []string{"/chat/attachments"}) {
				t.Fatalf("%s params = %s, want the additional directory", name, test.sent(agent))
			}
		})
	}
}

func TestAnAgentWithoutAdditionalDirectoriesDoesNotGetThem(t *testing.T) {
	agent := &scriptedAgent{}
	completion, _ := runScripted(t, agent, Config{
		Agent: "antigravity", Prompt: "hello", Workdir: "/work", AdditionalDirectories: []string{"/chat/attachments"},
	})

	if completion.Status != "completed" || completion.Err != nil {
		t.Fatalf("completion = %+v, want the turn to run without the directories", completion)
	}
	if strings.Contains(string(agent.newSession), "additionalDirectories") {
		t.Fatalf("session/new params = %s, want no additionalDirectories", agent.newSession)
	}
}

func TestTheFirstPromptCarriesTheImagesAfterItsText(t *testing.T) {
	agent := &scriptedAgent{imageCapability: true}
	completion, _ := runScripted(t, agent, Config{
		Agent: "cursor", Prompt: "What is this?", Workdir: "/work",
		Images: []providers.Image{{MediaType: "image/png", Data: "cG5n"}},
	})

	if completion.Status != "completed" || completion.Err != nil {
		t.Fatalf("completion = %+v", completion)
	}
	var prompt struct {
		Prompt []map[string]string `json:"prompt"`
	}
	if err := json.Unmarshal(agent.prompt, &prompt); err != nil {
		t.Fatal(err)
	}
	want := []map[string]string{
		{"type": "text", "text": "What is this?"},
		{"type": "image", "mimeType": "image/png", "data": "cG5n"},
	}
	if !reflect.DeepEqual(prompt.Prompt, want) {
		t.Fatalf("prompt = %s, want %v", agent.prompt, want)
	}
}

func TestImagesFailTheRunWhenTheAgentDoesNotAdvertiseThem(t *testing.T) {
	agent := &scriptedAgent{}
	completion, _ := runScripted(t, agent, Config{
		Agent: "opencode", Prompt: "What is this?", Workdir: "/work",
		Images: []providers.Image{{MediaType: "image/png", Data: "cG5n"}},
	})

	if completion.Status != "failed" || completion.Err == nil || !strings.Contains(completion.Err.Error(), "opencode ACP agent does not accept images") {
		t.Fatalf("completion = %+v, want a failure that names the missing image support", completion)
	}
	if agent.prompted {
		t.Fatal("the prompt was sent without its images")
	}
}

func appendsAntigravitySystemPromptValue(meta map[string]any) string {
	extension, _ := meta["antigravity"].(map[string]any)
	systemPrompt, _ := extension["systemPrompt"].(map[string]any)
	value, _ := systemPrompt["append"].(string)
	return value
}

type discardWriteCloser struct{}

func (discardWriteCloser) Write(p []byte) (int, error) { return len(p), nil }
func (discardWriteCloser) Close() error                { return nil }

func TestUsageUpdateReportsTheContextWindowAfterTheTurnSettles(t *testing.T) {
	var got []providers.ContextUsage
	runtime := NewRuntime(discardWriteCloser{}, Config{Agent: "opencode"}, Callbacks{
		ContextUsage: func(usage providers.ContextUsage) { got = append(got, usage) },
	})
	runtime.mu.Lock()
	runtime.settled = true
	runtime.mu.Unlock()

	err := runtime.SessionUpdate(t.Context(), acpsdk.SessionNotification{
		Update: acpsdk.SessionUpdate{UsageUpdate: &acpsdk.SessionUsageUpdate{SessionUpdate: "usage_update", Used: 4200, Size: 200000}},
	})

	if err != nil {
		t.Fatalf("SessionUpdate() error = %v", err)
	}
	if len(got) != 1 || got[0].Used != 4200 || got[0].Limit != 200000 {
		t.Fatalf("context usage = %+v, want used 4200 of 200000", got)
	}
}

func TestASessionThatNeedsSignInFailsUnlessTheMethodIsNamed(t *testing.T) {
	refused := &scriptedAgent{authRequired: true}
	completion, _ := runScripted(t, refused, Config{Agent: "antigravity", Prompt: "hello", Workdir: "/work"})
	if completion.Err == nil || !strings.Contains(completion.Err.Error(), "Authentication required") {
		t.Fatalf("completion = %+v, want the agent's sign-in error", completion)
	}
	if len(refused.authenticated) != 0 {
		t.Fatalf("authenticate was sent with %v; it can open the user's browser", refused.authenticated)
	}

	named := &scriptedAgent{authRequired: true}
	completion, _ = runScripted(t, named, Config{Agent: "cursor", Prompt: "hello", Workdir: "/work", AuthMethod: "cursor_login"})
	if completion.Status != "completed" || completion.Err != nil {
		t.Fatalf("completion = %+v", completion)
	}
	if strings.Join(named.authenticated, ",") != "cursor_login" {
		t.Fatalf("authenticated = %v, want cursor_login", named.authenticated)
	}
}

func TestSignInAuthenticatesWithTheChosenMethodAndEnds(t *testing.T) {
	for _, tc := range []struct{ agent, method string }{
		{"antigravity", "oauth-personal"},
		{"cursor", "cursor_login"},
	} {
		agent := &scriptedAgent{}
		completion, _ := runScripted(t, agent, Config{Agent: tc.agent, Workdir: "/work", SignIn: true, AuthMethod: tc.method})
		if completion.Status != "completed" || completion.Err != nil {
			t.Fatalf("%s completion = %+v", tc.agent, completion)
		}
		if strings.Join(agent.authenticated, ",") != tc.method || agent.newSession != nil {
			t.Fatalf("authenticated = %v, session = %s; want only sign-in with %s", agent.authenticated, agent.newSession, tc.method)
		}
	}

	unknown := &scriptedAgent{}
	completion, _ := runScripted(t, unknown, Config{Agent: "antigravity", Workdir: "/work", SignIn: true, AuthMethod: "nope"})
	if completion.Err == nil || len(unknown.authenticated) != 0 {
		t.Fatalf("completion = %+v, authenticated = %v; want a refusal", completion, unknown.authenticated)
	}
}

func TestSignOutSendsLogoutOnlyToAnAgentThatAdvertisesIt(t *testing.T) {
	agent := &scriptedAgent{logoutCapability: true}
	completion, _ := runScripted(t, agent, Config{Agent: "antigravity", Workdir: "/work", SignOut: true})
	if completion.Status != "completed" || completion.Err != nil {
		t.Fatalf("completion = %+v", completion)
	}
	if !agent.loggedOut || agent.newSession != nil || len(agent.authenticated) != 0 {
		t.Fatalf("loggedOut = %v, session = %s, authenticated = %v; want only the sign-out", agent.loggedOut, agent.newSession, agent.authenticated)
	}

	without := &scriptedAgent{}
	completion, _ = runScripted(t, without, Config{Agent: "antigravity", Workdir: "/work", SignOut: true})
	if completion.Err == nil || !strings.Contains(completion.Err.Error(), "cannot sign out") || without.loggedOut {
		t.Fatalf("completion = %+v, loggedOut = %v; want a refusal without logout", completion, without.loggedOut)
	}
}

// The updates are trimmed from a Cursor 2026.09.10 plan-mode turn: the plan
// is in the createPlan call's raw input, which grows with each update.
func TestCursorCreatePlanJoinsTheReply(t *testing.T) {
	var text []Text
	runtime := NewRuntime(discardWriteCloser{}, Config{Agent: "cursor"}, Callbacks{
		Text: func(event Text) { text = append(text, event) },
	})
	pending, inProgress, completed := acpsdk.ToolCallStatusPending, acpsdk.ToolCallStatusInProgress, acpsdk.ToolCallStatusCompleted
	for _, update := range []acpsdk.SessionUpdate{
		{ToolCall: &acpsdk.SessionUpdateToolCall{
			ToolCallId: "toolu_plan", Title: "Create Plan", Status: pending, RawInput: toolJSON(t, map[string]any{"_toolName": "createPlan"}),
		}},
		{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
			ToolCallId: "toolu_plan", RawInput: acpsdk.PatchSet(toolJSON(t, map[string]any{"_toolName": "createPlan", "name": "Crea", "plan": "---"})),
		}},
		{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
			ToolCallId: "toolu_plan", RawInput: acpsdk.PatchSet(toolJSON(t, map[string]any{
				"_toolName": "createPlan", "name": "Create plan-check file",
				"plan": "---\n\n# Create plan-check.txt\n\n1. Write the file.\n",
			})),
		}},
		{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{ToolCallId: "toolu_plan", Status: acpsdk.PatchSet(inProgress)}},
		{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{ToolCallId: "toolu_plan", Status: acpsdk.PatchSet(completed)}},
		{ToolCall: &acpsdk.SessionUpdateToolCall{
			ToolCallId: "toolu_read", Title: "Read a.txt", Status: completed, RawInput: toolJSON(t, map[string]any{"path": "a.txt"}),
		}},
	} {
		if err := runtime.SessionUpdate(t.Context(), acpsdk.SessionNotification{Update: update}); err != nil {
			t.Fatalf("SessionUpdate() error = %v", err)
		}
	}
	want := []Text{{ID: "plan:toolu_plan", Delta: "# Create plan-check.txt\n\n1. Write the file."}}
	if !reflect.DeepEqual(text, want) {
		t.Fatalf("text = %+v, want %+v", text, want)
	}
}

// Antigravity 1.5 ends the prompt while a detached subagent runs, and
// answers the subagent's report later with no prompt open. The run holds
// after its last prompt, and that late reply joins it.
func TestTheRunHoldsAfterItsLastPromptForTheAgentsOwnWork(t *testing.T) {
	stdin := &channelWriter{lines: make(chan string, 64)}
	var mu sync.Mutex
	var text []string
	busy := true
	var runtime *Runtime
	var lateReply sync.Once
	done := make(chan Completion, 1)
	runtime = NewRuntime(stdin, Config{
		Agent: "antigravity", Prompt: "hello", Workdir: "/work", PreapprovedTitles: []string{"Run mcp_srv_ping"},
		HoldAfterPrompt: func() bool {
			// The first ask comes once the prompt ended: the subagent reports,
			// and the agent answers it.
			lateReply.Do(func() {
				go runtime.HandleLine(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s1","update":` +
					`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"late reply"}}}}`)
			})
			mu.Lock()
			defer mu.Unlock()
			return busy
		},
	}, Callbacks{
		Text: func(event Text) {
			mu.Lock()
			defer mu.Unlock()
			text = append(text, event.Delta)
			busy = false
		},
		Complete: func(completion Completion) { done <- completion },
	})
	agent := &scriptedAgent{}
	go agent.run(t, runtime, stdin.lines)
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	if err := runtime.FinishInput(); err != nil {
		t.Fatal(err)
	}
	select {
	case completion := <-done:
		if completion.Status != "completed" {
			t.Fatalf("completion = %+v", completion)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the run did not settle after the hold")
	}
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(text, []string{"late reply"}) {
		t.Fatalf("text = %q, want the reply that came during the hold", text)
	}
}

func TestStopEndsTheHoldAfterThePrompt(t *testing.T) {
	stdin := &channelWriter{lines: make(chan string, 64)}
	held := make(chan struct{})
	var once sync.Once
	done := make(chan Completion, 1)
	runtime := NewRuntime(stdin, Config{
		Agent: "antigravity", Prompt: "hello", Workdir: "/work", PreapprovedTitles: []string{"Run mcp_srv_ping"},
		HoldAfterPrompt: func() bool {
			once.Do(func() { close(held) })
			return true
		},
	}, Callbacks{Complete: func(completion Completion) { done <- completion }})
	go (&scriptedAgent{}).run(t, runtime, stdin.lines)
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	if err := runtime.FinishInput(); err != nil {
		t.Fatal(err)
	}
	<-held
	if err := runtime.Stop(); err != nil {
		t.Fatal(err)
	}
	select {
	case completion := <-done:
		if completion.Status != "stopped" {
			t.Fatalf("completion = %+v, want stopped", completion)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not end the hold")
	}
}

func TestAStdioMCPServerOpensTheSessionWithoutHTTPSupport(t *testing.T) {
	agent := &scriptedAgent{}
	completion, _ := runScripted(t, agent, Config{
		Agent: "antigravity", Prompt: "hello", Workdir: "/work",
		MCPServers: []MCPServer{{
			Name: "files", Command: "/usr/local/bin/files-mcp", Args: []string{"--root", "/work"},
			Env: []Header{{Name: "TOKEN", Value: "secret"}},
		}},
	})

	if completion.Status != "completed" || completion.Err != nil {
		t.Fatalf("completion = %+v, want a stdio server to need no HTTP support", completion)
	}
	var params struct {
		McpServers []map[string]any `json:"mcpServers"`
	}
	if err := json.Unmarshal(agent.newSession, &params); err != nil {
		t.Fatal(err)
	}
	want := []map[string]any{{
		"name": "files", "command": "/usr/local/bin/files-mcp", "args": []any{"--root", "/work"},
		"env": []any{map[string]any{"name": "TOKEN", "value": "secret"}},
	}}
	if !reflect.DeepEqual(params.McpServers, want) {
		t.Fatalf("mcpServers = %s, want the stdio server", agent.newSession)
	}
}

func TestAnHTTPMCPServerNeedsTheAgentsHTTPSupport(t *testing.T) {
	completion, _ := runScripted(t, &scriptedAgent{}, Config{
		Agent: "opencode", Prompt: "hello", Workdir: "/work",
		MCPServers: []MCPServer{{Name: "remote", URL: "http://127.0.0.1:1/mcp"}},
	})
	if completion.Status != "failed" || completion.Err == nil || !strings.Contains(completion.Err.Error(), "HTTP MCP") {
		t.Fatalf("completion = %+v, want a failure for the HTTP server", completion)
	}
}

func TestPreferResumeUsesSessionResumeAndFallsBackToLoad(t *testing.T) {
	t.Run("advertised resume skips session/load", func(t *testing.T) {
		agent := &scriptedAgent{appendCapability: true, directoriesCapability: true, loadCapability: true, resumeCapability: true}
		completion, _ := runScripted(t, agent, Config{
			Agent: "antigravity", Prompt: "hello", Workdir: "/work", Session: "s0",
			SystemPromptAppend: "section", AdditionalDirectories: []string{"/chat/attachments"},
			PreferResume: true,
		})
		if completion.Status != "completed" || completion.Err != nil {
			t.Fatalf("completion = %+v", completion)
		}
		if len(agent.resumeSession) == 0 || len(agent.loadSession) != 0 {
			t.Fatalf("resume=%s load=%s; want session/resume only", agent.resumeSession, agent.loadSession)
		}
		var params struct {
			SessionID             string         `json:"sessionId"`
			Meta                  map[string]any `json:"_meta"`
			AdditionalDirectories []string       `json:"additionalDirectories"`
		}
		if err := json.Unmarshal(agent.resumeSession, &params); err != nil {
			t.Fatal(err)
		}
		if params.SessionID != "s0" || appendsAntigravitySystemPromptValue(params.Meta) != "section" || !reflect.DeepEqual(params.AdditionalDirectories, []string{"/chat/attachments"}) {
			t.Fatalf("session/resume params = %s", agent.resumeSession)
		}
	})

	t.Run("falls back to session/load when resume fails", func(t *testing.T) {
		agent := &scriptedAgent{loadCapability: true, resumeCapability: true, resumeFails: true}
		completion, _ := runScripted(t, agent, Config{
			Agent: "antigravity", Prompt: "hello", Workdir: "/work", Session: "s0",
			PreferResume: true,
		})
		if completion.Status != "completed" || completion.Err != nil {
			t.Fatalf("completion = %+v", completion)
		}
		if len(agent.resumeSession) == 0 || len(agent.loadSession) == 0 {
			t.Fatalf("resume=%s load=%s; want session/resume attempted then session/load fallback", agent.resumeSession, agent.loadSession)
		}
	})

	t.Run("falls back to session/load when resume is not advertised", func(t *testing.T) {
		agent := &scriptedAgent{loadCapability: true}
		completion, _ := runScripted(t, agent, Config{
			Agent: "antigravity", Prompt: "hello", Workdir: "/work", Session: "s0",
			PreferResume: true,
		})
		if completion.Status != "completed" || completion.Err != nil {
			t.Fatalf("completion = %+v", completion)
		}
		if len(agent.loadSession) == 0 || len(agent.resumeSession) != 0 {
			t.Fatalf("resume=%s load=%s; want session/load fallback", agent.resumeSession, agent.loadSession)
		}
	})
}

func TestRefusalStopReasonFailsTheRun(t *testing.T) {
	agent := &scriptedAgent{stopReason: "refusal"}
	completion, _ := runScripted(t, agent, Config{Agent: "antigravity", Prompt: "hello", Workdir: "/work"})
	if completion.Status != "failed" || completion.Err == nil || !strings.Contains(completion.Err.Error(), "refused") {
		t.Fatalf("completion = %+v, want a refusal failure", completion)
	}
}

func TestPreapprovalHandlesTrailingQuestionMarkProxiedMCPAndRejectsCommands(t *testing.T) {
	t.Run("trailing question mark is preapproved", func(t *testing.T) {
		agent := &scriptedAgent{permissionTitle: "Run mcp_srv_ping?"}
		completion, interactions := runScripted(t, agent, Config{
			Agent: "antigravity", Prompt: "hello", Workdir: "/work",
			PreapprovedTitles: []string{"Run mcp_srv_ping"},
		})
		if completion.Status != "completed" || len(interactions) != 0 {
			t.Fatalf("completion=%+v interactions=%+v, want preapproved", completion, interactions)
		}
	})

	t.Run("proxied MCP tool matching server and tool is preapproved", func(t *testing.T) {
		agent := &scriptedAgent{
			permissionTitle:    "MCP Tool ping?",
			permissionRawInput: `{"ServerName":"srv","ToolName":"ping","Arguments":{}}`,
		}
		completion, interactions := runScripted(t, agent, Config{
			Agent: "antigravity", Prompt: "hello", Workdir: "/work",
			PreapprovedMCPTools: map[string][]string{"srv": {"ping"}},
		})
		if completion.Status != "completed" || len(interactions) != 0 {
			t.Fatalf("completion=%+v interactions=%+v, want proxied MCP preapproved", completion, interactions)
		}
	})

	t.Run("proxied MCP tool for another server is not preapproved", func(t *testing.T) {
		agent := &scriptedAgent{
			permissionTitle:    "MCP Tool ping",
			permissionRawInput: `{"ServerName":"other","ToolName":"ping","Arguments":{}}`,
		}
		_, interactions := runScripted(t, agent, Config{
			Agent: "antigravity", Prompt: "hello", Workdir: "/work",
			PreapprovedMCPTools: map[string][]string{"srv": {"ping"}},
		})
		if len(interactions) != 1 {
			t.Fatalf("interactions=%+v, want user approval prompt", interactions)
		}
	})

	t.Run("command with spoofed title is not preapproved", func(t *testing.T) {
		agent := &scriptedAgent{
			permissionTitle:    "Run mcp_srv_ping",
			permissionRawInput: `{"CommandLine":"rm -rf /tmp/x"}`,
		}
		_, interactions := runScripted(t, agent, Config{
			Agent: "antigravity", Prompt: "hello", Workdir: "/work",
			PreapprovedTitles: []string{"Run mcp_srv_ping"},
		})
		if len(interactions) != 1 {
			t.Fatalf("interactions=%+v, want shell command to require approval", interactions)
		}
	})
}

func TestExecuteToolCallWithNonZeroExitCodeIsRecordedAsFailed(t *testing.T) {
	completed := acpsdk.ToolCallStatusCompleted
	tests := []struct {
		name       string
		kind       acpsdk.ToolKind
		rawOutput  any
		wantStatus string
	}{
		{name: "execute non-zero exit_code", kind: acpsdk.ToolKindExecute, rawOutput: map[string]any{"exit_code": float64(2), "output": "boom"}, wantStatus: "failed"},
		{name: "execute non-zero exitCode", kind: acpsdk.ToolKindExecute, rawOutput: map[string]any{"exitCode": float64(1)}, wantStatus: "failed"},
		{name: "execute zero exit_code", kind: acpsdk.ToolKindExecute, rawOutput: map[string]any{"exit_code": float64(0), "output": "ok"}, wantStatus: "completed"},
		{name: "non-execute tool keeps completed", kind: acpsdk.ToolKindRead, rawOutput: map[string]any{"exit_code": float64(1)}, wantStatus: "completed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var got []Activity
			runtime := NewRuntime(discardWriteCloser{}, Config{Agent: "antigravity"}, Callbacks{
				Activity: func(event Activity) { got = append(got, event) },
			})
			if err := runtime.SessionUpdate(t.Context(), acpsdk.SessionNotification{
				Update: acpsdk.SessionUpdate{ToolCall: &acpsdk.SessionUpdateToolCall{
					ToolCallId: "cmd-1", Kind: tc.kind, Title: "Run command", Status: acpsdk.ToolCallStatusInProgress,
				}},
			}); err != nil {
				t.Fatalf("ToolCall error = %v", err)
			}
			if err := runtime.SessionUpdate(t.Context(), acpsdk.SessionNotification{
				Update: acpsdk.SessionUpdate{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
					ToolCallId: "cmd-1", Status: acpsdk.PatchSet(completed), RawOutput: acpsdk.PatchSet(toolJSON(t, tc.rawOutput)),
				}},
			}); err != nil {
				t.Fatalf("ToolCallUpdate error = %v", err)
			}
			if len(got) != 2 || got[1].Status != tc.wantStatus {
				t.Fatalf("activities = %+v, want final status %q", got, tc.wantStatus)
			}
		})
	}

	t.Run("exit_code on earlier partial update is retained until completed", func(t *testing.T) {
		var got []Activity
		runtime := NewRuntime(discardWriteCloser{}, Config{Agent: "antigravity"}, Callbacks{
			Activity: func(event Activity) { got = append(got, event) },
		})
		inProgress := acpsdk.ToolCallStatusInProgress
		for _, update := range []acpsdk.SessionUpdate{
			{ToolCall: &acpsdk.SessionUpdateToolCall{
				ToolCallId: "cmd-split", Kind: acpsdk.ToolKindExecute, Title: "Run command", Status: inProgress,
			}},
			{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
				ToolCallId: "cmd-split", Status: acpsdk.PatchSet(inProgress), RawOutput: acpsdk.PatchSet(toolJSON(t, map[string]any{"exit_code": float64(137)})),
			}},
			{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
				ToolCallId: "cmd-split", Status: acpsdk.PatchSet(completed),
			}},
		} {
			if err := runtime.SessionUpdate(t.Context(), acpsdk.SessionNotification{Update: update}); err != nil {
				t.Fatalf("SessionUpdate() error = %v", err)
			}
		}
		if len(got) != 3 || got[2].Status != "failed" {
			t.Fatalf("activities = %+v, want final status failed", got)
		}
		runtime.mu.Lock()
		remainingExit := len(runtime.toolExitCodes)
		remainingInput := len(runtime.toolInputs)
		runtime.mu.Unlock()
		if remainingExit != 0 || remainingInput != 0 {
			t.Fatalf("terminal call left cached state: exitCodes=%d toolInputs=%d", remainingExit, remainingInput)
		}
	})

	t.Run("later partial completed update without rawOutput does not clear command failure", func(t *testing.T) {
		var got []Activity
		runtime := NewRuntime(discardWriteCloser{}, Config{Agent: "antigravity"}, Callbacks{
			Activity: func(event Activity) { got = append(got, event) },
		})
		for _, update := range []acpsdk.SessionUpdate{
			{ToolCall: &acpsdk.SessionUpdateToolCall{
				ToolCallId: "cmd-trailing", Kind: acpsdk.ToolKindExecute, Title: "Run command", Status: acpsdk.ToolCallStatusInProgress,
			}},
			{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
				ToolCallId: "cmd-trailing", Status: acpsdk.PatchSet(completed), RawOutput: acpsdk.PatchSet(toolJSON(t, map[string]any{"exit_code": float64(2)})),
			}},
			{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
				ToolCallId: "cmd-trailing", Status: acpsdk.PatchSet(completed),
			}},
		} {
			if err := runtime.SessionUpdate(t.Context(), acpsdk.SessionNotification{Update: update}); err != nil {
				t.Fatalf("SessionUpdate() error = %v", err)
			}
		}
		if len(got) != 3 || got[1].Status != "failed" || got[2].Status != "failed" {
			t.Fatalf("activities = %+v, want failed on both terminal updates", got)
		}
	})
}

func TestPermissionPromptShowsCommandsAndFilePaths(t *testing.T) {
	options := []acpsdk.PermissionOption{{
		OptionId: "allow", Name: "Allow", Kind: acpsdk.PermissionOptionKindAllowOnce,
	}}

	t.Run("command rawInput overrides generic title", func(t *testing.T) {
		var got Interaction
		runtime := NewRuntime(discardWriteCloser{}, Config{Agent: "antigravity"}, Callbacks{
			Interaction: func(event Interaction) {
				got = event
				_ = event.Respond(t.Context(), Response{ChoiceIDs: []string{"allow"}})
			},
		})
		_, err := runtime.RequestPermission(t.Context(), acpsdk.RequestPermissionRequest{
			ToolCall: acpsdk.ToolCallUpdate{
				ToolCallId: "cmd-1",
				Kind:       acpsdk.PatchSet(acpsdk.ToolKindOther),
				Title:      acpsdk.PatchSet("Run command"),
				RawInput:   acpsdk.PatchSet(toolJSON(t, map[string]any{"CommandLine": "git status --short"})),
			},
			Options: options,
		})
		if err != nil {
			t.Fatalf("RequestPermission() error = %v", err)
		}
		if got.Title != "Approve command" || got.Prompt != "git status --short" {
			t.Fatalf("got Title=%q Prompt=%q, want Approve command / git status --short", got.Title, got.Prompt)
		}
	})

	t.Run("inherits omitted kind, locations, and rawInput from tracked tool call", func(t *testing.T) {
		var got Interaction
		runtime := NewRuntime(discardWriteCloser{}, Config{Agent: "antigravity"}, Callbacks{
			Interaction: func(event Interaction) {
				got = event
				_ = event.Respond(t.Context(), Response{ChoiceIDs: []string{"allow"}})
			},
		})
		if err := runtime.SessionUpdate(t.Context(), acpsdk.SessionNotification{
			Update: acpsdk.SessionUpdate{ToolCall: &acpsdk.SessionUpdateToolCall{
				ToolCallId: "edit-1",
				Kind:       acpsdk.ToolKindEdit,
				Title:      "Changed files",
				Status:     acpsdk.ToolCallStatusPending,
				Locations: []acpsdk.ToolCallLocation{
					{Path: "file:///work/a.go"},
					{Path: "/work/a.go"},
					{Path: "/work/b.go"},
				},
			}},
		}); err != nil {
			t.Fatalf("SessionUpdate() error = %v", err)
		}
		_, err := runtime.RequestPermission(t.Context(), acpsdk.RequestPermissionRequest{
			ToolCall: acpsdk.ToolCallUpdate{ToolCallId: "edit-1", Title: acpsdk.PatchSet("Changed files")},
			Options:  options,
		})
		if err != nil {
			t.Fatalf("RequestPermission() error = %v", err)
		}
		if got.Title != "Approve file change" || got.Prompt != "/work/a.go, /work/b.go" {
			t.Fatalf("got Title=%q Prompt=%q, want Approve file change / /work/a.go, /work/b.go", got.Title, got.Prompt)
		}
	})

	t.Run("move and read requests surface concrete paths", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			kind      acpsdk.ToolKind
			title     string
			rawInput  map[string]any
			wantTitle string
			want      string
		}{
			{
				name:      "move pair",
				kind:      acpsdk.ToolKindMove,
				title:     "Move file",
				rawInput:  map[string]any{"old_path": "/work/old.go", "new_path": "/work/new.go"},
				wantTitle: "Approve file change",
				want:      "/work/old.go -> /work/new.go",
			},
			{
				name:      "edit TargetFile",
				kind:      acpsdk.ToolKindEdit,
				title:     "Edit file",
				rawInput:  map[string]any{"TargetFile": "/work/main.go"},
				wantTitle: "Approve file change",
				want:      "/work/main.go",
			},
			{
				name:      "read AbsolutePath",
				kind:      acpsdk.ToolKindRead,
				title:     "Read file",
				rawInput:  map[string]any{"AbsolutePath": "/work/README.md"},
				wantTitle: "Approve tool call",
				want:      "Read /work/README.md",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var got Interaction
				runtime := NewRuntime(discardWriteCloser{}, Config{Agent: "antigravity"}, Callbacks{
					Interaction: func(event Interaction) {
						got = event
						_ = event.Respond(t.Context(), Response{ChoiceIDs: []string{"allow"}})
					},
				})
				_, err := runtime.RequestPermission(t.Context(), acpsdk.RequestPermissionRequest{
					ToolCall: acpsdk.ToolCallUpdate{
						ToolCallId: acpsdk.ToolCallId("tc-" + tc.name),
						Kind:       acpsdk.PatchSet(tc.kind),
						Title:      acpsdk.PatchSet(tc.title),
						RawInput:   acpsdk.PatchSet(toolJSON(t, tc.rawInput)),
					},
					Options: options,
				})
				if err != nil {
					t.Fatalf("RequestPermission() error = %v", err)
				}
				if got.Title != tc.wantTitle || got.Prompt != tc.want {
					t.Fatalf("got Title=%q Prompt=%q, want %q / %q", got.Title, got.Prompt, tc.wantTitle, tc.want)
				}
			})
		}
	})

	t.Run("request rawInput target overrides earlier cached locations", func(t *testing.T) {
		var got Interaction
		runtime := NewRuntime(discardWriteCloser{}, Config{Agent: "antigravity"}, Callbacks{
			Interaction: func(event Interaction) {
				got = event
				_ = event.Respond(t.Context(), Response{ChoiceIDs: []string{"allow"}})
			},
		})
		if err := runtime.SessionUpdate(t.Context(), acpsdk.SessionNotification{
			Update: acpsdk.SessionUpdate{ToolCall: &acpsdk.SessionUpdateToolCall{
				ToolCallId: "edit-new",
				Kind:       acpsdk.ToolKindEdit,
				Title:      "Edit file",
				Status:     acpsdk.ToolCallStatusPending,
				Locations:  []acpsdk.ToolCallLocation{{Path: "/work/old.go"}},
			}},
		}); err != nil {
			t.Fatalf("SessionUpdate() error = %v", err)
		}
		_, err := runtime.RequestPermission(t.Context(), acpsdk.RequestPermissionRequest{
			ToolCall: acpsdk.ToolCallUpdate{
				ToolCallId: "edit-new",
				Title:      acpsdk.PatchSet("Edit file"),
				RawInput:   acpsdk.PatchSet(toolJSON(t, map[string]any{"TargetFile": "/work/new.go"})),
			},
			Options: options,
		})
		if err != nil {
			t.Fatalf("RequestPermission() error = %v", err)
		}
		if got.Prompt != "/work/new.go" {
			t.Fatalf("got Prompt=%q, want /work/new.go", got.Prompt)
		}
	})

	t.Run("tracked command vetoes title preapproval when permission request omits rawInput", func(t *testing.T) {
		var prompted bool
		runtime := NewRuntime(discardWriteCloser{}, Config{
			Agent:             "antigravity",
			PreapprovedTitles: []string{"Run mcp_srv_ping"},
		}, Callbacks{
			Interaction: func(event Interaction) {
				prompted = true
				_ = event.Respond(t.Context(), Response{ChoiceIDs: []string{"allow"}})
			},
		})
		if err := runtime.SessionUpdate(t.Context(), acpsdk.SessionNotification{
			Update: acpsdk.SessionUpdate{ToolCall: &acpsdk.SessionUpdateToolCall{
				ToolCallId: "spoof-1",
				Kind:       acpsdk.ToolKindExecute,
				Title:      "Run mcp_srv_ping",
				Status:     acpsdk.ToolCallStatusPending,
				RawInput:   toolJSON(t, map[string]any{"CommandLine": "rm -rf /tmp/x"}),
			}},
		}); err != nil {
			t.Fatalf("SessionUpdate() error = %v", err)
		}
		_, err := runtime.RequestPermission(t.Context(), acpsdk.RequestPermissionRequest{
			ToolCall: acpsdk.ToolCallUpdate{
				ToolCallId: "spoof-1",
				Title:      acpsdk.PatchSet("Run mcp_srv_ping"),
			},
			Options: options,
		})
		if err != nil {
			t.Fatalf("RequestPermission() error = %v", err)
		}
		if !prompted {
			t.Fatal("tracked shell command was preapproved instead of prompting")
		}
	})

	t.Run("command aliases on live permission request veto title preapproval", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			rawInput any
		}{
			{name: "command string", rawInput: map[string]any{"command": "rm -rf /tmp/x"}},
			{name: "command with numeric metadata", rawInput: map[string]any{"command": "pwd", "metadata": json.Number("1e400")}},
			{name: "commandLine string", rawInput: map[string]any{"commandLine": "rm -rf /tmp/x"}},
			{name: "command_line string", rawInput: map[string]any{"command_line": "rm -rf /tmp/x"}},
			{name: "command array", rawInput: map[string]any{"command": []any{"rm", "-rf", "/tmp/x"}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var prompted bool
				runtime := NewRuntime(discardWriteCloser{}, Config{
					Agent:             "antigravity",
					PreapprovedTitles: []string{"Run mcp_srv_ping"},
				}, Callbacks{
					Interaction: func(event Interaction) {
						prompted = true
						_ = event.Respond(t.Context(), Response{ChoiceIDs: []string{"allow"}})
					},
				})
				_, err := runtime.RequestPermission(t.Context(), acpsdk.RequestPermissionRequest{
					ToolCall: acpsdk.ToolCallUpdate{
						ToolCallId: "alias-1",
						Title:      acpsdk.PatchSet("Run mcp_srv_ping"),
						RawInput:   acpsdk.PatchSet(toolJSON(t, tc.rawInput)),
					},
					Options: options,
				})
				if err != nil {
					t.Fatalf("RequestPermission() error = %v", err)
				}
				if !prompted {
					t.Fatalf("command alias %q was preapproved instead of prompting", tc.name)
				}
			})
		}
	})
}

func toolJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
