// Test overview:
//
// System under test: the internal Codex app-server JSON-RPC runtime.
// These tests exercise initialization, thread and turn startup, resume policy, request rejection, event mapping, interruption, and terminal reconciliation.
// The suite protects protocol sequencing and provider-neutral callbacks without exposing wire types publicly.

package codexapp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRuntimeHandshakeStartsNewThreadAndTurn(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	var conversations []string
	runtime := New(&stdin, Config{Prompt: "hello", Workdir: "/workspace", Model: "gpt-5.5", Sandbox: "read-only"}, Callbacks{
		Conversation: func(id string) error {
			conversations = append(conversations, id)
			return nil
		},
	})
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	assertRPC(t, rpcLines(t, stdin.String())[0], "initialize", map[string]any{
		"clientInfo":   map[string]any{"name": "a3", "title": "a3", "version": "devel"},
		"capabilities": map[string]any{"experimentalApi": true},
	})

	runtime.HandleLine(`{"jsonrpc":"2.0","id":1,"result":{}}`)
	lines := rpcLines(t, stdin.String())
	if lines[1]["method"] != "initialized" {
		t.Fatalf("second message = %#v, want initialized notification", lines[1])
	}
	assertRPC(t, lines[2], "thread/start", map[string]any{
		"cwd":            "/workspace",
		"approvalPolicy": "on-request",
		"sandbox":        "read-only",
	})

	runtime.HandleLine(`{"jsonrpc":"2.0","id":2,"result":{"thread":{"id":"thread-1"}}}`)
	if !reflect.DeepEqual(conversations, []string{"thread-1"}) {
		t.Fatalf("conversations = %#v", conversations)
	}
	lines = rpcLines(t, stdin.String())
	assertRPC(t, lines[3], "turn/start", map[string]any{
		"threadId": "thread-1",
		"model":    "gpt-5.5",
		"input":    []any{map[string]any{"type": "text", "text": "hello"}},
	})
}

func TestRuntimeResumesConversation(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	runtime := New(&stdin, Config{Prompt: "again", Workdir: "/workspace", Conversation: "thread-old", Sandbox: "danger-full-access"}, Callbacks{})
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	runtime.HandleLine(`{"jsonrpc":"2.0","id":1,"result":{}}`)
	lines := rpcLines(t, stdin.String())
	assertRPC(t, lines[2], "thread/resume", map[string]any{
		"threadId":       "thread-old",
		"cwd":            "/workspace",
		"approvalPolicy": "on-request",
		"sandbox":        "danger-full-access",
	})
}

func TestRuntimeSetsProcessLocalExtraRootsBeforeStartingThread(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	roots := []string{"/skills/one", "/skills/two"}
	runtime := New(&stdin, Config{Prompt: "hello", Workdir: "/workspace", ExtraRoots: roots}, Callbacks{})
	roots[0] = "/mutated"
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	runtime.HandleLine(`{"id":1,"result":{}}`)

	lines := rpcLines(t, stdin.String())
	if len(lines) != 3 {
		t.Fatalf("messages = %#v, want initialize, initialized, and extraRoots", lines)
	}
	assertRPC(t, lines[2], "skills/extraRoots/set", map[string]any{
		"extraRoots": []any{"/skills/one", "/skills/two"},
	})

	runtime.HandleLine(`{"id":2,"result":{}}`)
	lines = rpcLines(t, stdin.String())
	assertRPC(t, lines[3], "thread/start", map[string]any{
		"cwd":            "/workspace",
		"approvalPolicy": "on-request",
	})
}

func TestRuntimeRoutesInteractionWhileExtraRootsRequestIsPending(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	var interaction Interaction
	runtime := New(&stdin, Config{
		Prompt:     "hello",
		Workdir:    "/workspace",
		ExtraRoots: []string{"/skills"},
	}, Callbacks{
		Interaction: func(event Interaction) { interaction = event },
	})
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	runtime.HandleLine(`{"id":1,"result":{}}`)

	lines := rpcLines(t, stdin.String())
	if len(lines) != 3 {
		t.Fatalf("messages = %#v, want initialize, initialized, and extraRoots", lines)
	}
	extraRootsID := lines[2]["id"]
	assertRPC(t, lines[2], "skills/extraRoots/set", map[string]any{
		"extraRoots": []any{"/skills"},
	})

	runtime.HandleLine(`{"id":"approval-rpc","method":"item/commandExecution/requestApproval","params":{"threadId":"thread-1","itemId":"cmd-1","command":"go test ./..."}}`)
	if interaction.ID != "cmd-1" || interaction.Kind != "permission" {
		t.Fatalf("interaction = %#v", interaction)
	}
	if got := rpcLines(t, stdin.String()); len(got) != 3 {
		t.Fatalf("messages before interaction reply = %#v, want extraRoots request still pending", got)
	}
	if err := interaction.Respond(context.Background(), Response{ChoiceIDs: []string{"decline"}}); err != nil {
		t.Fatal(err)
	}

	lines = rpcLines(t, stdin.String())
	wantReply := map[string]any{
		"id": "approval-rpc",
		"result": map[string]any{
			"decision": "decline",
		},
	}
	if len(lines) != 4 || !reflect.DeepEqual(lines[3], wantReply) {
		t.Fatalf("messages after interaction reply = %#v, want reply %#v", lines, wantReply)
	}

	runtime.HandleLine(fmt.Sprintf(`{"id":%v,"result":{}}`, extraRootsID))
	lines = rpcLines(t, stdin.String())
	if len(lines) != 5 {
		t.Fatalf("messages after extraRoots response = %#v, want thread/start", lines)
	}
	assertRPC(t, lines[4], "thread/start", map[string]any{
		"cwd":            "/workspace",
		"approvalPolicy": "on-request",
	})
}

func TestRuntimeDoesNotStartThreadWhenExtraRootsAreUnsupported(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	var gotErr error
	runtime := New(&stdin, Config{ExtraRoots: []string{"/skills"}}, Callbacks{
		Error: func(err error) { gotErr = err },
	})
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	runtime.HandleLine(`{"id":1,"result":{}}`)
	runtime.HandleLine(`{"id":2,"error":{"code":-32601,"message":"Method not found"}}`)

	if gotErr == nil || !strings.Contains(gotErr.Error(), "skills/extraRoots/set") {
		t.Fatalf("error = %v, want extra roots error", gotErr)
	}
	for _, line := range rpcLines(t, stdin.String()) {
		if line["method"] == "thread/start" || line["method"] == "turn/start" {
			t.Fatalf("submitted model work after policy failure: %#v", line)
		}
	}
}

func TestRuntimeRejectsUnsupportedSandbox(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	runtime := New(&stdin, Config{Sandbox: "host-filesystem"}, Callbacks{})
	err := runtime.Start()
	if err == nil || !strings.Contains(err.Error(), `unsupported codex sandbox "host-filesystem"`) {
		t.Fatalf("error = %v", err)
	}
	if stdin.Len() != 0 {
		t.Fatalf("stdin = %q, want no initialization request", stdin.String())
	}
}

func TestRuntimeRejectsUnsupportedServerRequests(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	var gotErr error
	runtime := New(&stdin, Config{}, Callbacks{Error: func(err error) { gotErr = err }})
	runtime.HandleLine(`{"jsonrpc":"2.0","id":1,"method":"item/tool/call","params":{}}`)
	if gotErr == nil || gotErr.Error() != `unsupported codex app-server request "item/tool/call"` {
		t.Fatalf("error = %v", gotErr)
	}
	if !runtime.Completed() {
		t.Fatal("runtime did not complete after unsupported server request")
	}
	if stdin.Len() != 0 {
		t.Fatalf("stdin = %q, want no response or handshake messages", stdin.String())
	}
}

func TestRuntimeStreamsTextAndReconcilesActivities(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	var texts []Text
	var activities []Activity
	var completion Completion
	runtime := New(&stdin, Config{}, Callbacks{
		Text:     func(event Text) { texts = append(texts, event) },
		Activity: func(event Activity) { activities = append(activities, event) },
		Complete: func(event Completion) { completion = event },
	})
	runtime.HandleLine(`{"method":"item/agentMessage/delta","params":{"itemId":"msg-1","delta":"hi"}}`)
	runtime.HandleLine(`{"method":"item/started","params":{"item":{"id":"cmd-1","type":"commandExecution","command":"go test ./...","cwd":"/workspace","status":"inProgress"}}}`)
	runtime.HandleLine(`{"method":"item/completed","params":{"item":{"id":"cmd-1","type":"commandExecution","command":"go test ./...","cwd":"/workspace","status":"completed"}}}`)
	runtime.HandleLine(`{"method":"item/started","params":{"item":{"id":"patch-1","type":"fileChange","changes":[{"path":"main.go","kind":"update","diff":"..."}],"status":"inProgress"}}}`)
	runtime.HandleLine(`{"method":"item/completed","params":{"item":{"id":"patch-1","type":"fileChange","changes":[{"path":"main.go","kind":"update","diff":"..."}],"status":"failed"}}}`)
	runtime.HandleLine(`{"method":"turn/completed","params":{"threadId":"thread-1","turn":{"id":"turn-1","status":"completed","items":[]}}}`)

	if !reflect.DeepEqual(texts, []Text{{ID: "msg-1", Delta: "hi"}}) {
		t.Fatalf("texts = %#v", texts)
	}
	want := []Activity{
		{ID: "cmd-1", Kind: "command", Status: "running", Label: "go test ./...", Detail: "/workspace"},
		{ID: "cmd-1", Kind: "command", Status: "completed", Label: "go test ./...", Detail: "/workspace"},
		{ID: "patch-1", Kind: "file-change", Status: "running", Label: "main.go"},
		{ID: "patch-1", Kind: "file-change", Status: "failed", Label: "main.go"},
	}
	if !reflect.DeepEqual(activities, want) {
		t.Fatalf("activities = %#v, want %#v", activities, want)
	}
	if completion.Status != "completed" || completion.Err != nil {
		t.Fatalf("completion = %#v", completion)
	}
}

func TestRuntimeAttributesChildThreadLifecycleAndOutput(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	var threads []Thread
	var texts []Text
	var activities []Activity
	var completion Completion
	runtime := New(&stdin, Config{}, Callbacks{
		Thread:   func(event Thread) { threads = append(threads, event) },
		Text:     func(event Text) { texts = append(texts, event) },
		Activity: func(event Activity) { activities = append(activities, event) },
		Complete: func(event Completion) { completion = event },
	})
	runtime.threadID = "root-thread"
	runtime.turnID = "root-turn"

	runtime.HandleLine(`{"method":"item/started","params":{"threadId":"root-thread","turnId":"root-turn","item":{"id":"spawn-1","type":"collabAgentToolCall","tool":"spawnAgent","senderThreadId":"root-thread","receiverThreadIds":["child-thread"],"agentsStates":{"child-thread":{"status":"running"}},"status":"inProgress"}}}`)
	runtime.HandleLine(`{"method":"item/agentMessage/delta","params":{"threadId":"child-thread","turnId":"child-turn","itemId":"child-message","delta":"child text"}}`)
	runtime.HandleLine(`{"method":"item/started","params":{"threadId":"child-thread","turnId":"child-turn","item":{"id":"cmd-1","type":"commandExecution","command":"go test ./...","cwd":"/workspace","status":"inProgress"}}}`)
	runtime.HandleLine(`{"method":"turn/completed","params":{"threadId":"child-thread","turn":{"id":"child-turn","status":"completed","items":[]}}}`)

	wantThreads := []Thread{
		{ID: "child-thread", ParentID: "", Status: "running"},
		{ID: "child-thread", ParentID: "", Status: "completed"},
	}
	if !reflect.DeepEqual(threads, wantThreads) {
		t.Fatalf("threads = %#v, want %#v", threads, wantThreads)
	}
	if !reflect.DeepEqual(texts, []Text{{ID: "child-message", ThreadID: "child-thread", Delta: "child text"}}) {
		t.Fatalf("texts = %#v", texts)
	}
	if len(activities) != 2 || activities[0].ThreadID != "" || activities[1].ThreadID != "child-thread" {
		t.Fatalf("activities = %#v", activities)
	}
	if completion.Status != "" {
		t.Fatalf("child completion settled root conversation: %#v", completion)
	}
}

func TestRuntimeReportsExplicitSkillInputsWithThreadAttribution(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	activities := []Activity{}
	runtime := New(&stdin, Config{}, Callbacks{
		Activity: func(event Activity) { activities = append(activities, event) },
	})
	runtime.threadID = "root-thread"

	for _, line := range []string{
		`{"method":"item/started","params":{"threadId":"root-thread","item":{"id":"root-message","type":"userMessage","content":[{"type":"text","text":"use it"},{"type":"skill","name":"documents","path":"/skills/documents/SKILL.md"}]}}}`,
		`{"method":"item/completed","params":{"threadId":"root-thread","item":{"id":"root-message","type":"userMessage","content":[{"type":"text","text":"use it"},{"type":"skill","name":"documents","path":"/skills/documents/SKILL.md"}]}}}`,
		`{"method":"item/started","params":{"threadId":"child-thread","item":{"id":"child-message","type":"userMessage","content":[{"type":"skill","name":"review","path":"/skills/review/SKILL.md"}]}}}`,
		`{"method":"item/completed","params":{"threadId":"child-thread","item":{"id":"child-message","type":"userMessage","content":[{"type":"skill","name":"review","path":"/skills/review/SKILL.md"}]}}}`,
	} {
		runtime.HandleLine(line)
	}

	want := []Activity{
		{ID: "root-message:skill:1", Kind: "skill", Status: "running", Label: "documents", Detail: "/skills/documents/SKILL.md"},
		{ID: "root-message:skill:1", Kind: "skill", Status: "completed", Label: "documents", Detail: "/skills/documents/SKILL.md"},
		{ID: "child-message:skill:0", ThreadID: "child-thread", Kind: "skill", Status: "running", Label: "review", Detail: "/skills/review/SKILL.md"},
		{ID: "child-message:skill:0", ThreadID: "child-thread", Kind: "skill", Status: "completed", Label: "review", Detail: "/skills/review/SKILL.md"},
	}
	if !reflect.DeepEqual(activities, want) {
		t.Fatalf("activities = %#v, want %#v", activities, want)
	}
}

func TestRuntimeStopCannotOvertakeRunningSkillCallback(t *testing.T) {
	var stdin bytes.Buffer
	runningCallback := make(chan struct{})
	releaseCallback := make(chan struct{})
	activities := []Activity{}
	var activitiesMu sync.Mutex
	runtime := New(&stdin, Config{}, Callbacks{
		Activity: func(event Activity) {
			if event.Status == "running" {
				close(runningCallback)
				<-releaseCallback
			}
			activitiesMu.Lock()
			activities = append(activities, event)
			activitiesMu.Unlock()
		},
	})

	handleDone := make(chan struct{})
	go func() {
		runtime.HandleLine(`{"method":"item/started","params":{"item":{"id":"message-1","type":"userMessage","content":[{"type":"skill","name":"documents","path":"/skills/documents/SKILL.md"}]}}}`)
		close(handleDone)
	}()
	<-runningCallback

	stopDone := make(chan error, 1)
	go func() { stopDone <- runtime.Stop() }()
	var earlyStopErr error
	stoppedEarly := false
	select {
	case earlyStopErr = <-stopDone:
		stoppedEarly = true
	case <-time.After(20 * time.Millisecond):
	}
	close(releaseCallback)
	<-handleDone
	if !stoppedEarly {
		if err := <-stopDone; err != nil {
			t.Fatal(err)
		}
	} else if earlyStopErr != nil {
		t.Fatal(earlyStopErr)
	}

	activitiesMu.Lock()
	got := append([]Activity(nil), activities...)
	activitiesMu.Unlock()
	if stoppedEarly {
		t.Fatalf("Stop completed before the running callback; activities = %#v", got)
	}
	want := []Activity{
		{ID: "message-1:skill:0", Kind: "skill", Status: "running", Label: "documents", Detail: "/skills/documents/SKILL.md"},
		{ID: "message-1:skill:0", Kind: "skill", Status: "stopped", Label: "documents", Detail: "/skills/documents/SKILL.md"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("activities = %#v, want %#v", got, want)
	}
}

func TestRuntimeIgnoresSkillActivitiesAfterSettlement(t *testing.T) {
	t.Parallel()

	activities := []Activity{}
	runtime := New(&bytes.Buffer{}, Config{}, Callbacks{
		Activity: func(event Activity) { activities = append(activities, event) },
	})
	runtime.complete("completed", nil)
	runtime.HandleLine(`{"method":"item/started","params":{"item":{"id":"message-1","type":"userMessage","content":[{"type":"skill","name":"documents","path":"/skills/documents/SKILL.md"}]}}}`)
	if len(activities) != 0 {
		t.Fatalf("post-settlement activities = %#v, want none", activities)
	}
}

func TestRuntimeDeduplicatesChildThreadSnapshots(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	var threads []Thread
	runtime := New(&stdin, Config{}, Callbacks{
		Thread: func(event Thread) { threads = append(threads, event) },
		Text:   func(Text) {},
	})
	runtime.threadID = "root-thread"

	line := `{"method":"item/started","params":{"threadId":"root-thread","item":{"id":"spawn-1","type":"collabAgentToolCall","tool":"spawnAgent","senderThreadId":"root-thread","receiverThreadIds":["child-thread"],"agentsStates":{"child-thread":{"status":"running"}},"status":"inProgress"}}}`
	runtime.HandleLine(line)
	runtime.HandleLine(line)
	runtime.HandleLine(`{"method":"item/agentMessage/delta","params":{"threadId":"child-thread","itemId":"child-message","delta":"hi"}}`)

	if !reflect.DeepEqual(threads, []Thread{{ID: "child-thread", Status: "running"}}) {
		t.Fatalf("threads = %#v", threads)
	}
}

func TestRuntimeDoesNotRegressTerminalChildThread(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	var threads []Thread
	runtime := New(&stdin, Config{}, Callbacks{
		Thread: func(event Thread) { threads = append(threads, event) },
		Text:   func(Text) {},
	})
	runtime.threadID = "root-thread"
	runtime.HandleLine(`{"method":"item/agentMessage/delta","params":{"threadId":"child-thread","itemId":"child-message","delta":"hi"}}`)
	runtime.HandleLine(`{"method":"turn/completed","params":{"threadId":"child-thread","turn":{"id":"child-turn","status":"completed","items":[]}}}`)
	runtime.HandleLine(`{"method":"item/agentMessage/delta","params":{"threadId":"child-thread","itemId":"child-message","delta":"!"}}`)

	want := []Thread{
		{ID: "child-thread", Status: "running"},
		{ID: "child-thread", Status: "completed"},
	}
	if !reflect.DeepEqual(threads, want) {
		t.Fatalf("threads = %#v, want %#v", threads, want)
	}
}

func TestRuntimeDoesNotCaptureChildThreadAsContinuation(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	var continuations []string
	var threads []Thread
	runtime := New(&stdin, Config{}, Callbacks{
		Thread: func(event Thread) { threads = append(threads, event) },
		Conversation: func(id string) error {
			continuations = append(continuations, id)
			return nil
		},
	})
	runtime.threadID = "root-thread"
	runtime.HandleLine(`{"method":"thread/started","params":{"thread":{"id":"child-thread"}}}`)

	if len(continuations) != 0 {
		t.Fatalf("continuations = %#v, want no child continuation", continuations)
	}
	if !reflect.DeepEqual(threads, []Thread{{ID: "child-thread", Status: "running"}}) {
		t.Fatalf("threads = %#v", threads)
	}
}

func TestRuntimeHandlesThreadStartConcurrentWithInterrupt(t *testing.T) {
	for range 100 {
		runtime := New(&bytes.Buffer{}, Config{}, Callbacks{})
		start := make(chan struct{})
		done := make(chan struct{}, 2)
		go func() {
			<-start
			_ = runtime.Interrupt()
			done <- struct{}{}
		}()
		go func() {
			<-start
			runtime.HandleLine(`{"method":"thread/started","params":{"thread":{"id":"root-thread"}}}`)
			done <- struct{}{}
		}()
		close(start)
		<-done
		<-done
	}
}

func TestRuntimeDeliversChildThreadNotificationWhileSkillsRequestIsPending(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	var threads []Thread
	var skillsResponse rpcResponse
	runtime := New(&stdin, Config{}, Callbacks{
		Thread: func(event Thread) { threads = append(threads, event) },
	})
	runtime.threadID = "root-thread"

	requestID, err := runtime.connection.request("skills/list", map[string]any{
		"cwds": []string{"/workspace"},
	}, func(response rpcResponse) error {
		skillsResponse = response
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	runtime.HandleLine(`{"method":"thread/started","params":{"thread":{"id":"child-thread"}}}`)
	if !reflect.DeepEqual(threads, []Thread{{ID: "child-thread", Status: "running"}}) {
		t.Fatalf("threads = %#v", threads)
	}
	if skillsResponse.Result != nil {
		t.Fatalf("skills response arrived before its response: %s", skillsResponse.Result)
	}

	runtime.HandleLine(fmt.Sprintf(`{"id":%d,"result":{"data":[]}}`, requestID))
	if string(skillsResponse.Result) != `{"data":[]}` {
		t.Fatalf("skills response = %s", skillsResponse.Result)
	}
}

func TestRuntimeInterruptsKnownTurn(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	runtime := New(&stdin, Config{}, Callbacks{})
	runtime.threadID = "thread-1"
	runtime.turnID = "turn-1"
	if err := runtime.Interrupt(); err != nil {
		t.Fatal(err)
	}
	assertRPC(t, rpcLines(t, stdin.String())[0], "turn/interrupt", map[string]any{"threadId": "thread-1", "turnId": "turn-1"})
}

func TestRuntimeQueuesOneInterruptUntilTurnStarts(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	runtime := New(&stdin, Config{}, Callbacks{})
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	if err := runtime.Interrupt(); err != nil {
		t.Fatal(err)
	}
	if err := runtime.Interrupt(); err != nil {
		t.Fatal(err)
	}

	runtime.HandleLine(`{"jsonrpc":"2.0","id":1,"result":{}}`)
	runtime.HandleLine(`{"jsonrpc":"2.0","id":2,"result":{"thread":{"id":"thread-1"}}}`)
	if err := runtime.Interrupt(); err != nil {
		t.Fatal(err)
	}
	runtime.HandleLine(`{"jsonrpc":"2.0","id":3,"result":{"turn":{"id":"turn-1"}}}`)

	lines := rpcLines(t, stdin.String())
	var interrupts []map[string]any
	for _, line := range lines {
		if line["method"] == "turn/interrupt" {
			interrupts = append(interrupts, line)
		}
	}
	if len(interrupts) != 1 {
		t.Fatalf("interrupts = %#v, want one queued interrupt", interrupts)
	}
	assertRPC(t, interrupts[0], "turn/interrupt", map[string]any{"threadId": "thread-1", "turnId": "turn-1"})
}

func TestRuntimeCompletionClearsQueuedInterrupt(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	runtime := New(&stdin, Config{}, Callbacks{})
	runtime.threadID = "thread-1"
	if err := runtime.Interrupt(); err != nil {
		t.Fatal(err)
	}
	runtime.complete("stopped", nil)
	runtime.HandleLine(`{"jsonrpc":"2.0","id":3,"result":{"turn":{"id":"turn-1"}}}`)

	if stdin.Len() != 0 {
		t.Fatalf("stdin = %q, want no interrupt after completion", stdin.String())
	}
}

func TestRuntimeCompletionCannotOvertakeInterruptWrite(t *testing.T) {
	t.Parallel()

	stdin := &blockingInterruptWriter{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	runtime := New(stdin, Config{}, Callbacks{})
	runtime.threadID = "thread-1"
	runtime.turnID = "turn-1"

	interruptDone := make(chan error, 1)
	go func() { interruptDone <- runtime.Interrupt() }()
	<-stdin.started

	completionDone := make(chan struct{})
	go func() {
		runtime.complete("completed", nil)
		close(completionDone)
	}()
	select {
	case <-completionDone:
		close(stdin.release)
		<-interruptDone
		t.Fatal("completion overtook an in-flight interrupt write")
	case <-time.After(20 * time.Millisecond):
	}

	close(stdin.release)
	if err := <-interruptDone; err != nil {
		t.Fatal(err)
	}
	select {
	case <-completionDone:
	case <-time.After(time.Second):
		t.Fatal("completion remained blocked after interrupt write")
	}
}

type blockingInterruptWriter struct {
	bytes.Buffer
	started chan struct{}
	release chan struct{}
}

func (w *blockingInterruptWriter) Write(p []byte) (int, error) {
	close(w.started)
	<-w.release
	return w.Buffer.Write(p)
}

func rpcLines(t *testing.T, raw string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, line := range bytes.Split([]byte(raw), []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var value map[string]any
		if err := json.Unmarshal(line, &value); err != nil {
			t.Fatalf("decode %q: %v", line, err)
		}
		lines = append(lines, value)
	}
	return lines
}

func assertRPC(t *testing.T, got map[string]any, method string, params map[string]any) {
	t.Helper()
	if got["method"] != method || !reflect.DeepEqual(got["params"], params) {
		t.Fatalf("RPC = %#v, want method %q params %#v", got, method, params)
	}
}
