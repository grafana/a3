package antigravity

// Grafana-local patch tests; not in upstream github.com/grafana/a3.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/grafana/a3/internal/providers"
)

const (
	rootID  = "7d40e54d-5977-4239-940b-246cdd81a12b"
	childID = "a357bf2720914589dd1ec49f7a816115"
	olderID = "0a591388-d9d9-439d-a2a0-90932fd25b39"
)

// profile writes agy's files in a temporary app data folder, in the shapes
// of agy 1.5.12.
type profile struct {
	t   *testing.T
	dir string
}

func newProfile(t *testing.T) profile {
	t.Helper()
	return profile{t: t, dir: t.TempDir()}
}

func (p profile) write(name string, data string) {
	p.t.Helper()
	path := filepath.Join(p.dir, "brain", name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		p.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		p.t.Fatal(err)
	}
}

func (p profile) writeJSON(name string, value any) {
	p.t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		p.t.Fatal(err)
	}
	p.write(name, string(data))
}

func (p profile) appendSteps(id string, steps ...map[string]any) {
	p.t.Helper()
	path := filepath.Join(p.dir, "brain", id, ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		p.t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		p.t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	for _, step := range steps {
		if err := json.NewEncoder(file).Encode(step); err != nil {
			p.t.Fatal(err)
		}
	}
}

func (p profile) launch(id, role, prompt, state string) {
	p.writeJSON(rootID+"/.system_generated/subagents/"+id+".json", map[string]any{
		"conversationId": id, "state": state, "subagentDescriptor": map[string]string{"typeName": "research", "role": role},
	})
	p.writeJSON(id+"/.system_generated/messages/launch.json", map[string]any{
		"sender": rootID, "content": prompt,
		"sourceMetadata": map[string]any{"tool": map[string]any{
			"conversationId": rootID, "stepIndex": 2,
			"toolCall": map[string]any{"id": "call_1134", "name": "invoke_subagent"},
		}},
	})
	p.writeJSON(id+"/.system_generated/messages/read.json", map[string]bool{"launch": true})
}

func poll(t *testing.T, children *Children) providers.StreamEvent {
	t.Helper()
	event, err := children.Poll()
	if err != nil {
		t.Fatal(err)
	}
	return event
}

func TestChildrenFollowsAChildThatStartsDuringTheRun(t *testing.T) {
	agy := newProfile(t)
	// A child of an earlier turn, and its report, are not this run's.
	agy.launch(olderID, "Earlier", "An earlier task", "SUBAGENT_STATE_ALIVE")
	agy.writeJSON(rootID+"/.system_generated/messages/old-report.json", map[string]any{"sender": olderID, "content": "done"})
	children, err := NewChildren(agy.dir, rootID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = children.Close() })
	if event := poll(t, children); len(event.Threads) != 0 {
		t.Fatalf("threads before a launch = %+v", event.Threads)
	}

	agy.launch(childID, "Readme Reader", "Read README.md and report the marker", "SUBAGENT_STATE_ALIVE")
	agy.appendSteps(childID,
		map[string]any{"step_index": 0, "type": "SYSTEM_MESSAGE", "status": "DONE", "content": "<SYSTEM_MESSAGE>\n[Message] sender=" + rootID + " content=Read README.md\n</SYSTEM_MESSAGE>"},
		map[string]any{"step_index": 1, "type": "PLANNER_RESPONSE", "status": "DONE", "tool_calls": []map[string]any{
			{"name": "view_file", "args": map[string]string{"AbsolutePath": `"/project/README.md"`}},
		}},
	)
	first := poll(t, children)
	wantStart := []providers.Thread{
		{ID: childID, Status: "running", Title: "Readme Reader"},
		{ID: childID, Status: "running", Title: "Readme Reader", Prompt: "Read README.md and report the marker"},
	}
	if !reflect.DeepEqual(first.Threads, wantStart) {
		t.Fatalf("threads = %+v\nwant %+v", first.Threads, wantStart)
	}
	wantCall := providers.Activity{
		ID: "antigravity:" + childID + ":1:0", ThreadID: childID, Kind: "tool", Status: "running",
		Label: "/project/README.md", Detail: `{"AbsolutePath":"/project/README.md"}`, Tool: "view_file",
	}
	if !reflect.DeepEqual(first.Activities, []providers.Activity{wantCall}) {
		t.Fatalf("activities = %+v\nwant %+v", first.Activities, wantCall)
	}

	// A step that agy writes again with more text reports only the new text.
	agy.appendSteps(childID,
		map[string]any{"step_index": 2, "type": "VIEW_FILE", "status": "DONE", "content": "2: child read marker 4242"},
		map[string]any{"step_index": 3, "type": "PLANNER_RESPONSE", "status": "RUNNING", "content": "marker 4242"},
		map[string]any{"step_index": 3, "type": "PLANNER_RESPONSE", "status": "DONE", "content": "marker 4242 found"},
	)
	agy.write(childID+"/.system_generated/logs/transcript.jsonl.partial", "ignored")
	second := poll(t, children)
	wantResult := wantCall
	wantResult.Status, wantResult.Detail = "completed", "2: child read marker 4242"
	if !reflect.DeepEqual(second.Activities, []providers.Activity{wantResult}) {
		t.Fatalf("activities = %+v\nwant the call completed with its result", second.Activities)
	}
	wantText := []providers.TextFragment{
		{ID: "antigravity:" + childID + ":3", ThreadID: childID, Text: "marker 4242", Complete: true},
		{ID: "antigravity:" + childID + ":3", ThreadID: childID, Delta: " found"},
	}
	if !reflect.DeepEqual(second.Text, wantText) {
		t.Fatalf("text = %+v\nwant %+v", second.Text, wantText)
	}

	// The child's report to the root ends it.
	agy.writeJSON(rootID+"/.system_generated/messages/report.json", map[string]any{"sender": childID, "content": "marker 4242 found"})
	third := poll(t, children)
	if want := []providers.Thread{{ID: childID, Status: "completed", Title: "Readme Reader", Prompt: "Read README.md and report the marker"}}; !reflect.DeepEqual(third.Threads, want) {
		t.Fatalf("threads after the report = %+v, want %+v", third.Threads, want)
	}
	if event := poll(t, children); len(event.Threads)+len(event.Text)+len(event.Activities) != 0 {
		t.Fatalf("a poll after the end = %+v, want nothing", event)
	}
}

func TestChildrenEndsAKilledChildAndOneThatWentIdle(t *testing.T) {
	agy := newProfile(t)
	children, err := NewChildren(agy.dir, rootID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = children.Close() })
	agy.launch(childID, "Self", "Reply with PONG", "SUBAGENT_STATE_ALIVE")
	agy.launch(olderID, "Killed", "Run forever", "SUBAGENT_STATE_KILLED")
	agy.writeJSON(rootID+"/.system_generated/messages/idle.json", map[string]any{
		"sender": "system", "content": "Subagent " + childID + " has gone idle.",
		"sourceMetadata": map[string]any{"conversationId": childID},
	})

	ended := map[string]string{}
	for _, thread := range poll(t, children).Threads {
		ended[thread.ID] = thread.Status
	}
	if want := map[string]string{childID: "completed", olderID: "stopped"}; !reflect.DeepEqual(ended, want) {
		t.Fatalf("last statuses = %v, want %v", ended, want)
	}
}

func TestChildrenWaitsForTheBrainFolderAndALineThatAgyStillWrites(t *testing.T) {
	agy := newProfile(t)
	children, err := NewChildren(agy.dir, rootID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = children.Close() })
	if event := poll(t, children); len(event.Threads) != 0 {
		t.Fatalf("threads without a brain folder = %+v", event.Threads)
	}
	agy.launch(childID, "Writer", "Write", "SUBAGENT_STATE_ALIVE")
	agy.write(childID+"/.system_generated/logs/transcript.jsonl", `{"step_index":1,"type":"PLANNER_RESPONSE","content":"half`)
	if event := poll(t, children); len(event.Text) != 0 || len(event.Threads) == 0 {
		t.Fatalf("first poll = %+v, want the child and no text from a partial line", event)
	}
	agy.write(childID+"/.system_generated/logs/transcript.jsonl", `{"step_index":1,"type":"PLANNER_RESPONSE","content":"half done"}`+"\n")
	text := poll(t, children).Text
	if len(text) != 1 || text[0].Text != "half done" {
		t.Fatalf("text = %+v, want the finished line", text)
	}
}

func TestNewChildrenRefusesAnIDThatIsNotAgys(t *testing.T) {
	if _, err := NewChildren(t.TempDir(), "../other"); err == nil || !strings.Contains(err.Error(), "not one agy makes") {
		t.Fatalf("NewChildren = %v, want an error for a path in the ID", err)
	}
}

func TestDataDirFollowsTheFlagsOfAgy(t *testing.T) {
	none := func(string) string { return "" }
	home := filepath.FromSlash("/home/u")
	gemini := filepath.FromSlash("/g")
	tests := []struct {
		name   string
		args   []string
		getenv func(string) string
		want   string
		err    string
	}{
		{name: "defaults", args: []string{"acp"}, getenv: none, want: filepath.Join(home, ".gemini", "antigravity-cli")},
		{name: "flags", args: []string{"acp", "--gemini-dir", gemini, "--app-data-dir=antigravity-acp"}, getenv: none, want: filepath.Join(gemini, "antigravity-acp")},
		{name: "absolute app data below the Gemini folder", args: []string{"acp", "--app-data-dir", "/abs"}, getenv: none, want: filepath.Join(home, ".gemini", "abs")},
		{name: "variable", args: []string{"acp"}, getenv: func(key string) string {
			if key == "ANTIGRAVITY_APP_DATA_DIR" {
				return "/x"
			}
			return ""
		}, err: "ANTIGRAVITY_APP_DATA_DIR"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := DataDir(test.args, test.getenv, home)
			if test.err != "" {
				if err == nil || !strings.Contains(err.Error(), test.err) {
					t.Fatalf("DataDir = %q, %v; want an error with %q", got, err, test.err)
				}
				return
			}
			if err != nil || got != test.want {
				t.Fatalf("DataDir = %q, %v; want %q", got, err, test.want)
			}
		})
	}
}

// The IDs of the live run that agy 1.5.12 recorded in testdata.
const (
	recordedRoot  = "fee7291e-c2cf-4662-a2ba-68c8b46e3788"
	recordedChild = "a923448b-e196-4cde-af4a-6861d0a41f02"
)

// installRecorded copies the files of a live TestLiveSubagent run of agy
// 1.5.12 into the profile at agy's paths. The test's temporary folder is
// /work, and the data folder, the model's thinking and its signature are
// redacted. In that run the root launched the child, wrote "Waiting for the
// subagent" and ended its prompt; the child had only its launch.
func (p profile) installRecorded() {
	p.t.Helper()
	recorded := map[string]string{
		"child-record.json":      recordedRoot + "/.system_generated/subagents/" + recordedChild + ".json",
		"root-transcript.jsonl":  recordedRoot + "/.system_generated/logs/transcript.jsonl",
		"child-transcript.jsonl": recordedChild + "/.system_generated/logs/transcript.jsonl",
		"child-launch.json":      recordedChild + "/.system_generated/messages/1baa529f-152d-45da-8552-2d68f88d8b11.json",
		"child-read.json":        recordedChild + "/.system_generated/messages/read.json",
	}
	for source, target := range recorded {
		data, err := os.ReadFile(filepath.Join("testdata", "agy-1.5.12-detached", source))
		if err != nil {
			p.t.Fatal(err)
		}
		p.write(target, string(data))
	}
}

func (p profile) appendRootSteps(steps ...map[string]any) {
	p.t.Helper()
	path := filepath.Join(p.dir, "brain", recordedRoot, ".system_generated", "logs", "transcript.jsonl")
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		p.t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	for _, step := range steps {
		if err := json.NewEncoder(file).Encode(step); err != nil {
			p.t.Fatal(err)
		}
	}
}

func TestChildrenKeepsTheTurnBusyForADetachedChildUntilTheRootAnswersIt(t *testing.T) {
	agy := newProfile(t)
	children, err := NewChildren(agy.dir, recordedRoot)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = children.Close() })

	agy.installRecorded()
	recorded := poll(t, children)
	want := []providers.Thread{{
		ID: recordedChild, Status: "running", Title: "File Reader", Prompt: "Read the file `/work/a.txt` and report the first word in it.",
	}}
	if len(recorded.Threads) == 0 || !reflect.DeepEqual(recorded.Threads[len(recorded.Threads)-1:], want) {
		t.Fatalf("threads = %+v, want %+v", recorded.Threads, want)
	}
	if len(recorded.Text)+len(recorded.Activities) != 0 {
		t.Fatalf("the launch alone reported work: %+v", recorded)
	}
	if !children.Busy() {
		t.Fatal("the root ended its prompt while the child runs: the turn must wait for it")
	}

	// The rest is not recorded: agy ended with the turn, and the child with
	// it. These lines follow the shapes above.
	agy.appendSteps(recordedChild,
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "tool_calls": []map[string]any{
			{"name": "view_file", "args": map[string]string{"AbsolutePath": `"/work/a.txt"`}},
		}},
		map[string]any{"step_index": 2, "source": "MODEL", "type": "VIEW_FILE", "status": "DONE", "content": "1: hello is the first word"},
		map[string]any{"step_index": 3, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "content": "The first word is hello."},
	)
	work := poll(t, children)
	if len(work.Activities) != 2 || len(work.Text) != 1 || work.Text[0].ThreadID != recordedChild {
		t.Fatalf("child work = %+v, want its call, its result and its text", work)
	}

	agy.writeJSON(recordedRoot+"/.system_generated/messages/report.json", map[string]any{
		"id": "report", "recipient": recordedRoot, "sender": recordedChild, "priority": "MESSAGE_PRIORITY_HIGH", "content": "hello",
	})
	reported := poll(t, children)
	if len(reported.Threads) != 1 || reported.Threads[0].Status != "completed" {
		t.Fatalf("threads after the report = %+v, want the child completed", reported.Threads)
	}
	if !children.Busy() {
		t.Fatal("the root has not read the report yet: its answer belongs to the turn")
	}

	agy.writeJSON(recordedRoot+"/.system_generated/messages/read.json", map[string]bool{"report": true})
	agy.appendRootSteps(map[string]any{"step_index": 8, "source": "SYSTEM", "type": "SYSTEM_MESSAGE", "status": "DONE", "content": "[Message] sender=" + recordedChild + " content=hello"})
	poll(t, children)
	if !children.Busy() {
		t.Fatal("the root read the report and has not answered yet")
	}
	agy.appendRootSteps(map[string]any{"step_index": 9, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "content": "hello"})
	poll(t, children)
	if children.Busy() {
		t.Fatal("the root answered; the turn can end")
	}
}

func TestChildrenGivesUpOnARootThatNeverAnswersAndStopsWhatStillRuns(t *testing.T) {
	agy := newProfile(t)
	children, err := NewChildren(agy.dir, recordedRoot)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = children.Close() })
	now := time.Now()
	children.now = func() time.Time { return now }
	agy.installRecorded()
	poll(t, children)

	if stopped := children.StopRunning(); len(stopped) != 1 || stopped[0].Status != "stopped" {
		t.Fatalf("StopRunning = %+v, want the running child stopped", stopped)
	}
	agy.writeJSON(recordedRoot+"/.system_generated/messages/report.json", map[string]any{
		"sender": recordedChild, "priority": "MESSAGE_PRIORITY_HIGH",
	})
	poll(t, children)
	if !children.Busy() {
		t.Fatal("an unread report wakes the root")
	}
	now = now.Add(replyWait)
	if children.Busy() {
		t.Fatalf("Busy after %s without a step, want false", replyWait)
	}
}

func TestChildrenKeepsTheTurnBusyForABackgroundTaskUntilTheRootAnswersIt(t *testing.T) {
	agy := newProfile(t)
	children, err := NewChildren(agy.dir, rootID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = children.Close() })
	now := time.Now()
	children.now = func() time.Time { return now }

	taskID := rootID + "/task-2"
	agy.appendSteps(rootID,
		map[string]any{"step_index": 0, "type": "USER_INPUT", "status": "DONE", "content": "run tests"},
		map[string]any{"step_index": 1, "type": "PLANNER_RESPONSE", "status": "DONE", "tool_calls": []map[string]any{
			{"name": "run_command", "args": map[string]string{"CommandLine": `"go test ./..."`, "WaitMsBeforeAsync": "500"}},
		}},
		map[string]any{"step_index": 2, "type": "GENERIC", "status": "RUNNING", "content": "Created At: 2026-12-09T18:00:00+01:00\nTool is running as a background task with task id: " + taskID + "\nTask Description: go test ./..."},
		map[string]any{"step_index": 3, "type": "PLANNER_RESPONSE", "status": "DONE", "content": "Running tests in the background."},
	)
	poll(t, children)
	if !children.Busy() {
		t.Fatal("Busy() = false while a background command task runs with no subagents")
	}

	// A timeout progress notice wakes the root while the task still runs.
	agy.writeJSON(rootID+"/.system_generated/messages/progress.json", map[string]any{
		"id": "progress", "sender": taskID, "priority": "MESSAGE_PRIORITY_HIGH",
		"content": "Background command is still running after 60s: go test ./...",
	})
	agy.writeJSON(rootID+"/.system_generated/messages/read.json", map[string]bool{"progress": true})
	agy.appendSteps(rootID,
		map[string]any{"step_index": 4, "type": "SYSTEM_MESSAGE", "status": "DONE", "content": "[Message] timestamp=2026-12-09T17:01:00Z sender=" + taskID + " priority=MESSAGE_PRIORITY_HIGH content=still running"},
		map[string]any{"step_index": 5, "type": "PLANNER_RESPONSE", "status": "DONE", "content": "Still waiting."},
	)
	poll(t, children)
	if !children.Busy() {
		t.Fatal("Busy() = false after a progress notice while the background task still runs")
	}

	// The task finishes, and agy marks the completion message read in read.json
	// before appending SYSTEM_MESSAGE to transcript.jsonl.
	agy.writeJSON(rootID+"/.system_generated/messages/done.json", map[string]any{
		"id": "done", "sender": taskID, "priority": "MESSAGE_PRIORITY_HIGH",
		"content": `Task id "` + taskID + `" finished with result:` + "\nCommand exited with code 0.",
	})
	agy.writeJSON(rootID+"/.system_generated/messages/read.json", map[string]bool{"progress": true, "done": true})
	poll(t, children)
	if !children.Busy() {
		t.Fatal("Busy() = false between read.json update and SYSTEM_MESSAGE write")
	}

	// The root wakes up and works across multiple tool steps lasting longer
	// than replyWait overall; each new root step refreshes the idle clock.
	agy.appendSteps(rootID,
		map[string]any{"step_index": 6, "type": "SYSTEM_MESSAGE", "status": "DONE", "content": "[Message] timestamp=2026-12-09T17:02:00Z sender=" + taskID + " priority=MESSAGE_PRIORITY_HIGH content=finished"},
		map[string]any{"step_index": 7, "type": "PLANNER_RESPONSE", "status": "DONE", "tool_calls": []map[string]any{
			{"name": "run_command", "args": map[string]string{"CommandLine": `"git status"`}},
		}},
	)
	poll(t, children)
	now = now.Add(replyWait - time.Minute)
	agy.appendSteps(rootID, map[string]any{"step_index": 8, "type": "GENERIC", "status": "DONE", "content": "clean"})
	poll(t, children)
	now = now.Add(replyWait - time.Minute)
	if !children.Busy() {
		t.Fatal("Busy() = false while the root is actively taking steps after the task ended")
	}

	agy.appendSteps(rootID, map[string]any{"step_index": 9, "type": "PLANNER_RESPONSE", "status": "DONE", "content": "Tests passed."})
	poll(t, children)
	if children.Busy() {
		t.Fatal("Busy() = true after the root finished answering the background task")
	}
}

func TestChildrenIgnoresDaemonAndCronTasksAndEndsCanceledOrTimerTasks(t *testing.T) {
	agy := newProfile(t)
	children, err := NewChildren(agy.dir, rootID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = children.Close() })

	daemonID := rootID + "/task-2"
	cronID := rootID + "/task-3"
	agy.appendSteps(rootID,
		map[string]any{"step_index": 1, "type": "PLANNER_RESPONSE", "status": "DONE", "tool_calls": []map[string]any{
			{"name": "run_command", "args": map[string]string{"CommandLine": `"npm run dev"`, "IsDaemon": "true"}},
			{"name": "schedule", "args": map[string]string{"CronExpression": `"*/5 * * * *"`, "Prompt": `"poll"`}},
		}},
		map[string]any{"step_index": 2, "type": "GENERIC", "status": "RUNNING", "content": "Tool is running as a background task with task id: " + daemonID},
		map[string]any{"step_index": 3, "type": "GENERIC", "status": "RUNNING", "content": "Tool is running as a background task with task id: " + cronID},
		map[string]any{"step_index": 4, "type": "PLANNER_RESPONSE", "status": "DONE", "content": "Started daemon and cron."},
	)
	poll(t, children)
	if children.Busy() {
		t.Fatal("Busy() = true for IsDaemon / cron tasks, want false")
	}

	// A one-shot timer keeps the turn open until it fires and the root replies.
	timerID := rootID + "/task-6"
	agy.appendSteps(rootID,
		map[string]any{"step_index": 5, "type": "PLANNER_RESPONSE", "status": "DONE", "tool_calls": []map[string]any{
			{"name": "schedule", "args": map[string]string{"DurationSeconds": "10", "Prompt": `"check"`}},
		}},
		map[string]any{"step_index": 6, "type": "GENERIC", "status": "RUNNING", "content": "Tool is running as a background task with task id: " + timerID},
		map[string]any{"step_index": 7, "type": "PLANNER_RESPONSE", "status": "DONE", "content": "Waiting on timer."},
	)
	poll(t, children)
	if !children.Busy() {
		t.Fatal("Busy() = false while a one-shot schedule timer runs")
	}

	agy.writeJSON(rootID+"/.system_generated/messages/timer.json", map[string]any{
		"id": "timer", "sender": timerID, "priority": "MESSAGE_PRIORITY_HIGH", "content": "check",
	})
	agy.writeJSON(rootID+"/.system_generated/messages/read.json", map[string]bool{"timer": true})
	agy.appendSteps(rootID,
		map[string]any{"step_index": 8, "type": "SYSTEM_MESSAGE", "status": "DONE", "content": "[Message] sender=" + timerID + " priority=MESSAGE_PRIORITY_HIGH content=check"},
		map[string]any{"step_index": 9, "type": "PLANNER_RESPONSE", "status": "DONE", "content": "Timer handled."},
	)
	poll(t, children)
	if children.Busy() {
		t.Fatal("Busy() = true after one-shot timer fired and root replied")
	}

	// A canceled task posts a LOW-priority message and does not wait for a wake.
	canceledID := rootID + "/task-11"
	agy.appendSteps(rootID,
		map[string]any{"step_index": 10, "type": "PLANNER_RESPONSE", "status": "DONE", "tool_calls": []map[string]any{
			{"name": "run_command", "args": map[string]string{"CommandLine": `"sleep 60"`}},
		}},
		map[string]any{"step_index": 11, "type": "GENERIC", "status": "RUNNING", "content": "Tool is running as a background task with task id: " + canceledID},
		map[string]any{"step_index": 12, "type": "PLANNER_RESPONSE", "status": "DONE", "content": "Killed it."},
	)
	poll(t, children)
	if !children.Busy() {
		t.Fatal("Busy() = false before cancel message")
	}
	agy.writeJSON(rootID+"/.system_generated/messages/canceled.json", map[string]any{
		"id": "canceled", "sender": canceledID, "priority": "MESSAGE_PRIORITY_LOW",
		"content": `Task id "` + canceledID + `" was canceled with result:` + "\nTool execution was canceled",
	})
	poll(t, children)
	if children.Busy() {
		t.Fatal("Busy() = true after background task was canceled with LOW priority")
	}
}

func TestChildrenEmitsReportMessageAsTextAndOmitsRootSendMessage(t *testing.T) {
	agy := newProfile(t)
	children, err := NewChildren(agy.dir, rootID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = children.Close() })

	agy.launch(childID, "Frontend Perf Auditor", "Audit frontend performance", "SUBAGENT_STATE_ALIVE")
	agy.appendSteps(childID,
		map[string]any{"step_index": 1, "type": "PLANNER_RESPONSE", "status": "DONE", "tool_calls": []map[string]any{
			{"name": "read_file", "args": map[string]string{"Path": `"/project/app.tsx"`}},
			{"name": "grep_search", "args": map[string]string{"Query": `"useMemo"`, "SearchPath": `"/project"`}},
			{"name": "find_by_name", "args": map[string]string{"Pattern": `"*.tsx"`, "SearchDirectory": `"/project"`}},
			{"name": "edit_file", "args": map[string]string{"Path": `"/project/app.tsx"`}},
			{"name": "write_file", "args": map[string]string{"Path": `"/project/new.tsx"`}},
			{"name": "search_web", "args": map[string]string{"query": `"react profiling"`}},
		}},
	)
	work := poll(t, children)
	gotLabels := make([][3]string, 0, len(work.Activities))
	for _, a := range work.Activities {
		gotLabels = append(gotLabels, [3]string{a.Tool, a.Kind, a.Label})
	}
	wantLabels := [][3]string{
		{"read_file", "tool", "/project/app.tsx"},
		{"grep_search", "tool", "useMemo"},
		{"find_by_name", "tool", "*.tsx"},
		{"edit_file", "file-change", "/project/app.tsx"},
		{"write_file", "file-change", "/project/new.tsx"},
		{"search_web", "web-search", "react profiling"},
	}
	if !reflect.DeepEqual(gotLabels, wantLabels) {
		t.Fatalf("activities = %+v\nwant %+v", gotLabels, wantLabels)
	}

	// Complete the six work steps, then report back to the root via send_message
	// with no planner text of its own.
	agy.appendSteps(childID,
		map[string]any{"step_index": 2, "type": "READ_FILE", "status": "DONE", "content": "ok"},
		map[string]any{"step_index": 3, "type": "GREP_SEARCH", "status": "DONE", "content": "ok"},
		map[string]any{"step_index": 4, "type": "FIND_BY_NAME", "status": "DONE", "content": "ok"},
		map[string]any{"step_index": 5, "type": "EDIT_FILE", "status": "DONE", "content": "ok"},
		map[string]any{"step_index": 6, "type": "WRITE_FILE", "status": "DONE", "content": "ok"},
		map[string]any{"step_index": 7, "type": "SEARCH_WEB", "status": "DONE", "content": "ok"},
		map[string]any{"step_index": 8, "type": "PLANNER_RESPONSE", "status": "DONE", "tool_calls": []map[string]any{
			{"name": "send_message", "args": map[string]string{
				"Recipient": `"` + rootID + `"`,
				"Message":   `"## Frontend Audit\nFound 3 hot paths."`,
			}},
		}},
		map[string]any{"step_index": 9, "type": "SEND_MESSAGE", "status": "DONE", "content": "Message sent"},
	)
	agy.writeJSON(rootID+"/.system_generated/messages/report-1.json", map[string]any{
		"sender":  childID,
		"content": "## Frontend Audit\nFound 3 hot paths.",
	})
	done := poll(t, children)
	for _, a := range done.Activities {
		if a.Tool == "send_message" {
			t.Fatalf("successful root send_message should be omitted, got %+v", a)
		}
	}
	wantText := []providers.TextFragment{{
		ID:       "antigravity:" + childID + ":report:report-1",
		ThreadID: childID,
		Text:     "## Frontend Audit\nFound 3 hot paths.",
		Complete: true,
	}}
	if !reflect.DeepEqual(done.Text, wantText) {
		t.Fatalf("report text = %+v\nwant %+v", done.Text, wantText)
	}
	if len(done.Threads) != 1 || done.Threads[0].Status != "completed" {
		t.Fatalf("threads = %+v, want completed", done.Threads)
	}
}

func TestChildrenReportsFailedRootSendMessageAndPeerSendMessage(t *testing.T) {
	agy := newProfile(t)
	children, err := NewChildren(agy.dir, rootID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = children.Close() })

	agy.launch(childID, "Worker", "Coordinate and report", "SUBAGENT_STATE_ALIVE")
	agy.appendSteps(childID,
		map[string]any{"step_index": 1, "type": "PLANNER_RESPONSE", "status": "DONE", "tool_calls": []map[string]any{
			{"name": "send_message", "args": map[string]string{
				"Recipient": `"` + olderID + `"`,
				"Message":   `"\nChecking schema changes\nDetails below"`,
			}},
			{"name": "send_message", "args": map[string]string{
				"Recipient": `"` + rootID + `"`,
				"Message":   `"Report body"`,
			}},
		}},
		map[string]any{"step_index": 2, "type": "SEND_MESSAGE", "status": "DONE", "content": "sent"},
		map[string]any{"step_index": 3, "type": "SEND_MESSAGE", "status": "ERROR", "error": "recipient unavailable"},
	)
	got := poll(t, children)
	if len(got.Activities) != 3 {
		t.Fatalf("activities = %+v, want peer running+completed and failed root send_message", got.Activities)
	}
	if got.Activities[0].Label != "Checking schema changes" || got.Activities[0].Status != "running" {
		t.Fatalf("peer running activity = %+v", got.Activities[0])
	}
	if got.Activities[1].Label != "Checking schema changes" || got.Activities[1].Status != "completed" {
		t.Fatalf("peer completed activity = %+v", got.Activities[1])
	}
	if got.Activities[2].Tool != "send_message" || got.Activities[2].Status != "failed" || got.Activities[2].Detail != "recipient unavailable" {
		t.Fatalf("failed root activity = %+v", got.Activities[2])
	}
}

func TestChildrenDoesNotEmitIdleNoticeAsReportText(t *testing.T) {
	agy := newProfile(t)
	children, err := NewChildren(agy.dir, rootID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = children.Close() })

	agy.launch(childID, "Silent", "Check files", "SUBAGENT_STATE_ALIVE")
	agy.writeJSON(rootID+"/.system_generated/messages/idle.json", map[string]any{
		"sender": "system", "content": "Subagent " + childID + " has gone idle.",
		"sourceMetadata": map[string]any{"conversationId": childID},
	})
	got := poll(t, children)
	if len(got.Text) != 0 {
		t.Fatalf("system idle notice should not emit report text, got %+v", got.Text)
	}
}

func TestChildrenEmitsReportEvenAfterSystemIdleNotice(t *testing.T) {
	agy := newProfile(t)
	children, err := NewChildren(agy.dir, rootID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = children.Close() })

	agy.launch(childID, "Auditor", "Audit perf", "SUBAGENT_STATE_ALIVE")
	// System idle notice sorts before the child's report file.
	agy.writeJSON(rootID+"/.system_generated/messages/000-idle.json", map[string]any{
		"sender": "system", "content": "Subagent " + childID + " has gone idle.",
		"sourceMetadata": map[string]any{"conversationId": childID},
	})
	agy.writeJSON(rootID+"/.system_generated/messages/999-report.json", map[string]any{
		"sender": childID, "content": "Found 2 bottlenecks.",
	})
	got := poll(t, children)
	wantText := []providers.TextFragment{{
		ID:       "antigravity:" + childID + ":report:999-report",
		ThreadID: childID,
		Text:     "Found 2 bottlenecks.",
		Complete: true,
	}}
	if !reflect.DeepEqual(got.Text, wantText) {
		t.Fatalf("report text after idle notice = %+v\nwant %+v", got.Text, wantText)
	}
}

func TestChildrenReportDedupOnlySkipsActuallyEmittedPlannerText(t *testing.T) {
	agy := newProfile(t)
	children, err := NewChildren(agy.dir, rootID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = children.Close() })

	agy.launch(childID, "Auditor", "Audit perf", "SUBAGENT_STATE_ALIVE")
	agy.appendSteps(childID,
		map[string]any{"step_index": 1, "type": "PLANNER_RESPONSE", "status": "RUNNING", "content": "Initial draft"},
		// A non-prefix rewrite of the same step is not emitted as text.
		map[string]any{"step_index": 1, "type": "PLANNER_RESPONSE", "status": "DONE", "content": "Final rewritten report"},
	)
	poll(t, children)

	agy.writeJSON(rootID+"/.system_generated/messages/report.json", map[string]any{
		"sender": childID, "content": "Final rewritten report",
	})
	got := poll(t, children)
	wantText := []providers.TextFragment{{
		ID:       "antigravity:" + childID + ":report:report",
		ThreadID: childID,
		Text:     "Final rewritten report",
		Complete: true,
	}}
	if !reflect.DeepEqual(got.Text, wantText) {
		t.Fatalf("report matching unemitted rewrite should still be emitted: got %+v\nwant %+v", got.Text, wantText)
	}
}

func TestChildManageTaskToolActivityFormatting(t *testing.T) {
	t.Parallel()
	agy := newProfile(t)
	children, err := NewChildren(agy.dir, rootID)
	if err != nil {
		t.Fatalf("NewChildren() error = %v", err)
	}
	defer func() { _ = children.Close() }()

	childID := "child-mt"
	agy.launch(childID, "Worker", "Check background tasks", "SUBAGENT_STATE_RUNNING")
	agy.appendSteps(childID,
		map[string]any{
			"step_index": 2,
			"type":       "PLANNER_RESPONSE",
			"status":     "DONE",
			"tool_calls": []map[string]any{
				{"name": "manage_task", "args": map[string]any{"Action": `"list"`}},
				{"name": "manage_task", "args": map[string]any{"Action": `"kill"`, "TaskId": `"child-mt/task-5"`}},
			},
		},
	)

	got, err := children.Poll()
	if err != nil {
		t.Fatalf("Poll() error = %v", err)
	}
	if len(got.Activities) != 2 {
		t.Fatalf("got %d activities, want 2: %+v", len(got.Activities), got.Activities)
	}
	if got.Activities[0].Tool != "manage_task:list" || got.Activities[0].Label != "background tasks" {
		t.Errorf("activity[0] = %+v, want manage_task:list / background tasks", got.Activities[0])
	}
	if got.Activities[1].Tool != "manage_task:kill" || got.Activities[1].Label != "task-5" {
		t.Errorf("activity[1] = %+v, want manage_task:kill / task-5", got.Activities[1])
	}
}

func TestChildrenRevivesCompletedSubagentOnSendMessage(t *testing.T) {
	agy := newProfile(t)
	children, err := NewChildren(agy.dir, rootID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = children.Close() })

	agy.launch(childID, "Worker", "First task", "SUBAGENT_STATE_ALIVE")
	poll(t, children)

	// Child reports and finishes its first task.
	agy.writeJSON(rootID+"/.system_generated/messages/report-1.json", map[string]any{
		"sender": childID, "content": "First result",
	})
	firstDone := poll(t, children)
	if len(firstDone.Threads) != 1 || firstDone.Threads[0].Status != "completed" {
		t.Fatalf("after first report threads = %+v, want completed", firstDone.Threads)
	}
	if children.Busy() {
		t.Fatal("Busy() = true after completed child with no unread waking message")
	}

	// Root sends a follow-up send_message to the same child.
	agy.writeJSON(childID+"/.system_generated/messages/followup.json", map[string]any{
		"sender": rootID, "content": "Check one more file",
		"sourceMetadata": map[string]any{"tool": map[string]any{
			"conversationId": rootID, "toolCall": map[string]any{"id": "call_2", "name": "send_message"},
		}},
	})
	agy.appendSteps(childID,
		map[string]any{"step_index": 10, "type": "PLANNER_RESPONSE", "status": "DONE", "content": "Checking second file"},
	)
	revived := poll(t, children)
	if len(revived.Threads) != 1 || revived.Threads[0].Status != "running" {
		t.Fatalf("revived threads = %+v, want running", revived.Threads)
	}
	if len(revived.Text) != 1 || revived.Text[0].Text != "Checking second file" {
		t.Fatalf("revived text = %+v, want Checking second file", revived.Text)
	}
	if !children.Busy() {
		t.Fatal("Busy() = false while revived child is running")
	}

	// Child reads the follow-up, reports back again, and completes.
	agy.writeJSON(childID+"/.system_generated/messages/read.json", map[string]bool{"launch": true, "followup": true})
	agy.writeJSON(rootID+"/.system_generated/messages/report-2.json", map[string]any{
		"sender": childID, "content": "Second result",
	})
	secondDone := poll(t, children)
	if len(secondDone.Threads) != 1 || secondDone.Threads[0].Status != "completed" {
		t.Fatalf("after second report threads = %+v, want completed", secondDone.Threads)
	}
	if len(secondDone.Text) != 1 || secondDone.Text[0].Text != "Second result" {
		t.Fatalf("second report text = %+v, want Second result", secondDone.Text)
	}
}

func TestChildrenAdoptsPriorSubagentRevivedBySendMessageWithoutReplayingOldSteps(t *testing.T) {
	agy := newProfile(t)
	agy.launch(olderID, "Earlier Worker", "Old task", "SUBAGENT_STATE_ALIVE")
	agy.appendSteps(olderID,
		map[string]any{"step_index": 1, "type": "PLANNER_RESPONSE", "status": "DONE", "content": "Old reply from previous turn"},
	)

	children, err := NewChildren(agy.dir, rootID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = children.Close() })

	if event := poll(t, children); len(event.Threads) != 0 || len(event.Text) != 0 {
		t.Fatalf("prior child should stay idle before send_message: %+v", event)
	}

	agy.writeJSON(olderID+"/.system_generated/messages/wake.json", map[string]any{
		"sender": rootID, "content": "Follow up after restart",
		"sourceMetadata": map[string]any{"tool": map[string]any{
			"conversationId": rootID, "toolCall": map[string]any{"id": "call_9", "name": "send_message"},
		}},
	})
	agy.appendSteps(olderID,
		map[string]any{"step_index": 2, "type": "PLANNER_RESPONSE", "status": "DONE", "content": "New work after wake"},
	)

	got := poll(t, children)
	if len(got.Threads) == 0 || got.Threads[0].ID != olderID || got.Threads[0].Status != "running" {
		t.Fatalf("adopted threads = %+v, want %s running", got.Threads, olderID)
	}
	if len(got.Text) != 1 || got.Text[0].Text != "New work after wake" {
		t.Fatalf("adopted text = %+v, want only new step without replaying old turn", got.Text)
	}
	if !children.Busy() {
		t.Fatal("Busy() = false while adopted prior subagent is running")
	}
}

func TestChildrenKeepsRunningWhenReportAndFollowUpArriveInSamePoll(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		report1Timestamp  string
		followUpTimestamp string
		report2Timestamp  string
	}{
		{
			name:              "with timestamps",
			report1Timestamp:  "2026-12-01T11:16:00.000000Z",
			followUpTimestamp: "2026-12-01T11:16:00.100000Z",
			report2Timestamp:  "2026-12-01T11:16:02.000000Z",
		},
		{
			name: "without timestamps",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			agy := newProfile(t)
			children, err := NewChildren(agy.dir, rootID)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = children.Close() })

			agy.launch(childID, "Worker", "First task", "SUBAGENT_STATE_ALIVE")
			poll(t, children)

			// Both the first report and the follow-up send_message land before the next poll.
			report1 := map[string]any{"sender": childID, "content": "First result"}
			if tc.report1Timestamp != "" {
				report1["timestamp"] = tc.report1Timestamp
			}
			agy.writeJSON(rootID+"/.system_generated/messages/report-1.json", report1)

			followUp := map[string]any{
				"sender": rootID, "content": "Second task",
				"sourceMetadata": map[string]any{"tool": map[string]any{
					"conversationId": rootID, "toolCall": map[string]any{"id": "call_2", "name": "send_message"},
				}},
			}
			if tc.followUpTimestamp != "" {
				followUp["timestamp"] = tc.followUpTimestamp
			}
			agy.writeJSON(childID+"/.system_generated/messages/followup.json", followUp)

			samePoll := poll(t, children)
			if len(samePoll.Text) != 1 || samePoll.Text[0].Text != "First result" {
				t.Fatalf("same-poll text = %+v, want First result", samePoll.Text)
			}
			for _, thread := range samePoll.Threads {
				if thread.Status == "completed" {
					t.Fatalf("child completed despite same-poll follow-up: %+v", samePoll.Threads)
				}
			}
			if !children.Busy() {
				t.Fatal("Busy() = false while same-poll follow-up is still running")
			}

			// Child reads the follow-up, runs the second task, and reports back.
			agy.writeJSON(childID+"/.system_generated/messages/read.json", map[string]bool{"launch": true, "followup": true})
			agy.appendSteps(childID,
				map[string]any{"step_index": 12, "type": "PLANNER_RESPONSE", "status": "DONE", "content": "Second work"},
			)
			report2 := map[string]any{"sender": childID, "content": "Second result"}
			if tc.report2Timestamp != "" {
				report2["timestamp"] = tc.report2Timestamp
			}
			agy.writeJSON(rootID+"/.system_generated/messages/report-2.json", report2)

			done := poll(t, children)
			if len(done.Threads) != 1 || done.Threads[0].Status != "completed" {
				t.Fatalf("after second report threads = %+v, want completed", done.Threads)
			}
			if len(done.Text) != 2 || done.Text[0].Text != "Second work" || done.Text[1].Text != "Second result" {
				t.Fatalf("second task text = %+v, want Second work + Second result", done.Text)
			}
		})
	}

	t.Run("same-poll read follow-up settled by a newer report still completes", func(t *testing.T) {
		t.Parallel()
		agy := newProfile(t)
		children, err := NewChildren(agy.dir, rootID)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = children.Close() })

		agy.launch(childID, "Worker", "First task", "SUBAGENT_STATE_ALIVE")
		poll(t, children)

		agy.writeJSON(childID+"/.system_generated/messages/followup.json", map[string]any{
			"sender": rootID, "content": "Quick steering note", "timestamp": "2026-12-01T11:16:00.000000Z",
			"sourceMetadata": map[string]any{"tool": map[string]any{
				"conversationId": rootID, "toolCall": map[string]any{"id": "call_3", "name": "send_message"},
			}},
		})
		agy.writeJSON(childID+"/.system_generated/messages/read.json", map[string]bool{"launch": true, "followup": true})
		agy.writeJSON(rootID+"/.system_generated/messages/report.json", map[string]any{
			"sender": childID, "content": "Done with note", "timestamp": "2026-12-01T11:16:05.000000Z",
		})

		done := poll(t, children)
		if len(done.Threads) != 1 || done.Threads[0].Status != "completed" {
			t.Fatalf("threads = %+v, want completed", done.Threads)
		}
	})

	t.Run("prior report newer than unread follow-up does not end child early", func(t *testing.T) {
		t.Parallel()
		agy := newProfile(t)
		children, err := NewChildren(agy.dir, rootID)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = children.Close() })

		agy.launch(childID, "Worker", "First task", "SUBAGENT_STATE_ALIVE")
		poll(t, children)

		// Root sends a follow-up while the child is still running the first task.
		// The child has not marked followup read in read.json yet.
		agy.writeJSON(childID+"/.system_generated/messages/followup.json", map[string]any{
			"sender": rootID, "content": "Second task", "timestamp": "2026-12-01T11:16:00.000000Z",
			"sourceMetadata": map[string]any{"tool": map[string]any{
				"conversationId": rootID, "toolCall": map[string]any{"id": "call_4", "name": "send_message"},
			}},
		})
		poll(t, children)

		// Child finishes the earlier task AFTER followup's timestamp without having read followup.
		agy.writeJSON(rootID+"/.system_generated/messages/report-1.json", map[string]any{
			"sender": childID, "content": "First result", "timestamp": "2026-12-01T11:16:02.000000Z",
		})
		first := poll(t, children)
		if len(first.Text) != 1 || first.Text[0].Text != "First result" {
			t.Fatalf("first report text = %+v, want First result", first.Text)
		}
		for _, thread := range first.Threads {
			if thread.Status == "completed" {
				t.Fatalf("child completed while follow-up was still unread: %+v", first.Threads)
			}
		}
		if !children.Busy() {
			t.Fatal("Busy() = false while follow-up is still unread")
		}

		// Child reads the follow-up and reports the second task's result.
		agy.writeJSON(childID+"/.system_generated/messages/read.json", map[string]bool{"launch": true, "followup": true})
		agy.writeJSON(rootID+"/.system_generated/messages/report-2.json", map[string]any{
			"sender": childID, "content": "Second result", "timestamp": "2026-12-01T11:16:05.000000Z",
		})
		done := poll(t, children)
		if len(done.Threads) != 1 || done.Threads[0].Status != "completed" {
			t.Fatalf("after second report threads = %+v, want completed", done.Threads)
		}
	})

	t.Run("completion deferred by unreadable read.json retries once read.json becomes readable", func(t *testing.T) {
		t.Parallel()
		agy := newProfile(t)
		children, err := NewChildren(agy.dir, rootID)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = children.Close() })

		agy.launch(childID, "Worker", "First task", "SUBAGENT_STATE_ALIVE")
		poll(t, children)

		agy.writeJSON(childID+"/.system_generated/messages/followup.json", map[string]any{
			"sender": rootID, "content": "Second task", "timestamp": "2026-12-01T11:16:00.000000Z",
			"sourceMetadata": map[string]any{"tool": map[string]any{
				"conversationId": rootID, "toolCall": map[string]any{"id": "call_5", "name": "send_message"},
			}},
		})
		poll(t, children)

		// Final report arrives while read.json is temporarily mid-write (invalid JSON),
		// alongside an older idle notice that sorts later by filename.
		readPath := filepath.Join(agy.dir, "brain", childID, ".system_generated", "messages", "read.json")
		if err := os.WriteFile(readPath, []byte(`{"launch": true,`), 0o600); err != nil {
			t.Fatal(err)
		}
		agy.writeJSON(rootID+"/.system_generated/messages/001-report-final.json", map[string]any{
			"sender": childID, "content": "Final result", "timestamp": "2026-12-01T11:16:05.000000Z",
		})
		agy.writeJSON(rootID+"/.system_generated/messages/999-old-idle.json", map[string]any{
			"sender": "system", "content": "Subagent " + childID + " has gone idle.",
			"timestamp":      "2026-12-01T11:15:59.000000Z",
			"sourceMetadata": map[string]any{"conversationId": childID},
		})
		deferred := poll(t, children)
		if len(deferred.Text) != 1 || deferred.Text[0].Text != "Final result" {
			t.Fatalf("deferred report text = %+v, want Final result", deferred.Text)
		}
		for _, thread := range deferred.Threads {
			if thread.Status == "completed" {
				t.Fatalf("child completed while read.json was mid-write: %+v", deferred.Threads)
			}
		}

		// read.json finishes flushing with followup marked read; no second report arrives.
		agy.writeJSON(childID+"/.system_generated/messages/read.json", map[string]bool{"launch": true, "followup": true})
		done := poll(t, children)
		if len(done.Threads) != 1 || done.Threads[0].Status != "completed" {
			t.Fatalf("after read.json flush threads = %+v, want completed", done.Threads)
		}
		if len(done.Text) != 0 {
			t.Fatalf("retried completion duplicated report text: %+v", done.Text)
		}
		if children.Busy() {
			t.Fatal("Busy() = true after deferred completion settled")
		}
	})
}

func TestChildrenClearsScheduleTimerCancelledByMatchingMessage(t *testing.T) {
	t.Parallel()
	agy := newProfile(t)
	children, err := NewChildren(agy.dir, rootID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = children.Close() })

	cmdTask := rootID + "/task-285"
	timerTask := rootID + "/task-288"
	neverTimer := rootID + "/task-289"
	anyTimer := rootID + "/task-290"

	// Root runs a background command and schedules three timers: one bound to
	// cmdTask, one with TimerCondition "never", and one with "any".
	agy.appendSteps(rootID,
		map[string]any{
			"step_index": 284, "type": "PLANNER_RESPONSE", "status": "DONE",
			"tool_calls": []map[string]any{
				{"name": "run_command", "args": map[string]any{"CommandLine": `"go test ./..."`}},
			},
		},
		map[string]any{
			"step_index": 285, "type": "GENERIC", "status": "RUNNING",
			"content": "Tool is running as a background task with task id: " + cmdTask,
		},
		map[string]any{
			"step_index": 287, "type": "PLANNER_RESPONSE", "status": "DONE",
			"tool_calls": []map[string]any{
				{
					"name": "schedule",
					"args": map[string]any{
						"DurationSeconds": "120",
						"Prompt":          `"Check task-285"`,
						"TimerCondition":  `"` + cmdTask + `"`,
					},
				},
				{
					"name": "schedule",
					"args": map[string]any{
						"DurationSeconds": "120",
						"Prompt":          `"Always fire"`,
						"TimerCondition":  `"never"`,
					},
				},
				{
					"name": "schedule",
					"args": map[string]any{
						"DurationSeconds": "120",
						"Prompt":          `"Cancel on any"`,
						"TimerCondition":  `"any"`,
					},
				},
			},
		},
		map[string]any{
			"step_index": 288, "type": "GENERIC", "status": "RUNNING",
			"content": "Tool is running as a background task with task id: " + timerTask,
		},
		map[string]any{
			"step_index": 289, "type": "GENERIC", "status": "RUNNING",
			"content": "Tool is running as a background task with task id: " + neverTimer,
		},
		map[string]any{
			"step_index": 290, "type": "GENERIC", "status": "RUNNING",
			"content": "Tool is running as a background task with task id: " + anyTimer,
		},
	)
	poll(t, children)
	if !children.Busy() {
		t.Fatal("Busy() = false while command and timers are active")
	}

	// cmdTask finishes and wakes the root. agy silently cancels timerTask and
	// anyTimer without writing message files for them, while neverTimer stays.
	agy.writeJSON(rootID+"/.system_generated/messages/cmd-done.json", map[string]any{
		"sender": cmdTask, "priority": "MESSAGE_PRIORITY_HIGH", "content": "exit 0",
	})
	agy.writeJSON(rootID+"/.system_generated/messages/read.json", map[string]bool{"cmd-done": true})
	agy.appendSteps(rootID,
		map[string]any{
			"step_index": 291, "type": "SYSTEM_MESSAGE", "status": "DONE",
			"content": "<SYSTEM_MESSAGE>\n[Message] sender=" + cmdTask + " priority=MESSAGE_PRIORITY_HIGH content=exit 0\n</SYSTEM_MESSAGE>",
		},
		map[string]any{
			"step_index": 292, "type": "PLANNER_RESPONSE", "status": "DONE",
			"content": "All tests passed.",
		},
	)
	poll(t, children)
	if children.tasks[timerTask] {
		t.Fatalf("timer %s with matching TimerCondition stayed in tasks: %v", timerTask, children.tasks)
	}
	if children.tasks[anyTimer] {
		t.Fatalf("timer %s with TimerCondition=any stayed in tasks: %v", anyTimer, children.tasks)
	}
	if !children.tasks[neverTimer] || !children.Busy() {
		t.Fatalf("timer %s with TimerCondition=never should remain active: tasks=%v busy=%v", neverTimer, children.tasks, children.Busy())
	}

	// Once neverTimer fires and root replies, Busy() drops cleanly to false.
	agy.writeJSON(rootID+"/.system_generated/messages/never-done.json", map[string]any{
		"sender": neverTimer, "priority": "MESSAGE_PRIORITY_HIGH", "content": "Always fire",
	})
	agy.writeJSON(rootID+"/.system_generated/messages/read.json", map[string]bool{"cmd-done": true, "never-done": true})
	agy.appendSteps(rootID,
		map[string]any{
			"step_index": 293, "type": "SYSTEM_MESSAGE", "status": "DONE",
			"content": "<SYSTEM_MESSAGE>\n[Message] sender=" + neverTimer + " priority=MESSAGE_PRIORITY_HIGH content=Always fire\n</SYSTEM_MESSAGE>",
		},
		map[string]any{
			"step_index": 294, "type": "PLANNER_RESPONSE", "status": "DONE",
			"content": "Done.",
		},
	)
	poll(t, children)
	if children.Busy() {
		t.Fatal("Busy() = true after all timers settled and root replied")
	}
}

func TestChildrenExpiresOverdueOneShotScheduleTimer(t *testing.T) {
	t.Parallel()
	agy := newProfile(t)
	children, err := NewChildren(agy.dir, rootID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = children.Close() })

	base := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	now := base
	children.now = func() time.Time { return now }

	timerTask := rootID + "/task-10"
	agy.appendSteps(rootID,
		map[string]any{
			"step_index": 9, "type": "PLANNER_RESPONSE", "status": "DONE",
			"tool_calls": []map[string]any{
				{"name": "schedule", "args": map[string]any{"DurationSeconds": "60", "Prompt": `"Check"`}},
			},
		},
		map[string]any{
			"step_index": 10, "type": "GENERIC", "status": "RUNNING",
			"created_at": base.Format(time.RFC3339Nano),
			"content":    "Tool is running as a background task with task id: " + timerTask,
		},
		map[string]any{
			"step_index": 11, "type": "PLANNER_RESPONSE", "status": "DONE",
			"content": "Waiting for timer.",
		},
	)
	poll(t, children)
	if !children.Busy() {
		t.Fatal("Busy() = false before one-shot timer expires")
	}

	now = base.Add(60*time.Second + 30*time.Second - time.Second)
	if !children.Busy() {
		t.Fatal("Busy() = false during timer grace window")
	}

	now = base.Add(60*time.Second + 30*time.Second)
	if children.Busy() {
		t.Fatal("Busy() = true after one-shot timer deadline and grace elapsed")
	}
}

func TestChildrenClearsTaskKilledByManageTask(t *testing.T) {
	t.Parallel()
	agy := newProfile(t)
	children, err := NewChildren(agy.dir, rootID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = children.Close() })

	bgTask := rootID + "/task-20"
	agy.appendSteps(rootID,
		map[string]any{
			"step_index": 19, "type": "PLANNER_RESPONSE", "status": "DONE",
			"tool_calls": []map[string]any{
				{"name": "schedule", "args": map[string]any{"DurationSeconds": "600", "Prompt": `"Later"`}},
			},
		},
		map[string]any{
			"step_index": 20, "type": "GENERIC", "status": "RUNNING",
			"content": "Tool is running as a background task with task id: " + bgTask,
		},
	)
	poll(t, children)
	if !children.Busy() {
		t.Fatal("Busy() = false before kill")
	}

	// A failed manage_task kill keeps the task tracked.
	agy.appendSteps(rootID,
		map[string]any{
			"step_index": 21, "type": "PLANNER_RESPONSE", "status": "DONE",
			"tool_calls": []map[string]any{
				{"name": "manage_task", "args": map[string]any{"Action": `"kill"`, "TaskId": `"task-20"`}},
			},
		},
		map[string]any{
			"step_index": 22, "type": "GENERIC", "status": "ERROR",
			"error": "transient error",
		},
		map[string]any{
			"step_index": 23, "type": "PLANNER_RESPONSE", "status": "DONE",
			"content": "Retrying.",
		},
	)
	poll(t, children)
	if !children.Busy() {
		t.Fatal("Busy() = false after failed manage_task kill")
	}

	// A successful manage_task kill clears the task even without a message file.
	agy.appendSteps(rootID,
		map[string]any{
			"step_index": 24, "type": "PLANNER_RESPONSE", "status": "DONE",
			"tool_calls": []map[string]any{
				{"name": "manage_task", "args": map[string]any{"Action": `"kill"`, "TaskId": `"task-20"`}},
			},
		},
		map[string]any{
			"step_index": 25, "type": "GENERIC", "status": "DONE",
			"content": "Killed task-20",
		},
		map[string]any{
			"step_index": 26, "type": "PLANNER_RESPONSE", "status": "DONE",
			"content": "Cancelled.",
		},
	)
	poll(t, children)
	if children.Busy() {
		t.Fatal("Busy() = true after successful manage_task kill and root reply")
	}
}

func TestChildrenDoesNotReAddTaskWhoseReportArrivedBeforeRunningStep(t *testing.T) {
	t.Parallel()
	agy := newProfile(t)
	children, err := NewChildren(agy.dir, rootID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = children.Close() })

	fastTask := rootID + "/task-42"
	// Message file lands and is polled before the root transcript flushes RUNNING.
	agy.writeJSON(rootID+"/.system_generated/messages/fast-done.json", map[string]any{
		"sender": fastTask, "priority": "MESSAGE_PRIORITY_HIGH", "content": "exit 0",
	})
	agy.writeJSON(rootID+"/.system_generated/messages/read.json", map[string]bool{"fast-done": true})
	poll(t, children)

	// Root transcript flushes RUNNING and final reply on the next poll.
	agy.appendSteps(rootID,
		map[string]any{
			"step_index": 42, "type": "GENERIC", "status": "RUNNING",
			"content": "Tool is running as a background task with task id: " + fastTask,
		},
		map[string]any{
			"step_index": 43, "type": "PLANNER_RESPONSE", "status": "DONE",
			"content": "Finished.",
		},
	)
	poll(t, children)
	if children.Busy() {
		t.Fatalf("Busy() = true for fast task whose report arrived before RUNNING step: tasks=%v", children.tasks)
	}
}

func TestChildrenProgressNoticeDoesNotCancelMatchingTimers(t *testing.T) {
	t.Parallel()
	agy := newProfile(t)
	children, err := NewChildren(agy.dir, rootID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = children.Close() })

	cmdTask := rootID + "/task-50"
	cmdTimer := rootID + "/task-51"
	anyTimer := rootID + "/task-52"

	agy.appendSteps(rootID,
		map[string]any{
			"step_index": 49, "type": "PLANNER_RESPONSE", "status": "DONE",
			"tool_calls": []map[string]any{
				{"name": "run_command", "args": map[string]any{"CommandLine": `"long-build"`}},
				{"name": "schedule", "args": map[string]any{"DurationSeconds": "300", "Prompt": `"Check build"`, "TimerCondition": `"` + cmdTask + `"`}},
				{"name": "schedule", "args": map[string]any{"DurationSeconds": "300", "Prompt": `"Any wake"`, "TimerCondition": `"any"`}},
			},
		},
		map[string]any{
			"step_index": 50, "type": "GENERIC", "status": "RUNNING",
			"content": "Tool is running as a background task with task id: " + cmdTask,
		},
		map[string]any{
			"step_index": 51, "type": "GENERIC", "status": "RUNNING",
			"content": "Tool is running as a background task with task id: " + cmdTimer,
		},
		map[string]any{
			"step_index": 52, "type": "GENERIC", "status": "RUNNING",
			"content": "Tool is running as a background task with task id: " + anyTimer,
		},
	)
	poll(t, children)

	// A periodic progress notice from cmdTask must keep both cmdTask and its timers alive.
	agy.writeJSON(rootID+"/.system_generated/messages/progress.json", map[string]any{
		"sender": cmdTask, "priority": "MESSAGE_PRIORITY_HIGH",
		"content": "Background command is still running after 60s.",
	})
	agy.writeJSON(rootID+"/.system_generated/messages/read.json", map[string]bool{"progress": true})
	agy.appendSteps(rootID,
		map[string]any{
			"step_index": 53, "type": "SYSTEM_MESSAGE", "status": "DONE",
			"content": "<SYSTEM_MESSAGE>\n[Message] sender=" + cmdTask + " priority=MESSAGE_PRIORITY_HIGH content=Background command is still running after 60s.\n</SYSTEM_MESSAGE>",
		},
		map[string]any{
			"step_index": 54, "type": "PLANNER_RESPONSE", "status": "DONE",
			"content": "Still waiting.",
		},
	)
	poll(t, children)
	if !children.tasks[cmdTask] || !children.tasks[cmdTimer] || !children.tasks[anyTimer] || !children.Busy() {
		t.Fatalf("progress notice prematurely cleared live task or timers: tasks=%v busy=%v", children.tasks, children.Busy())
	}

	// Once cmdTask posts its terminal completion message, both matching timers clear.
	agy.writeJSON(rootID+"/.system_generated/messages/done.json", map[string]any{
		"sender": cmdTask, "priority": "MESSAGE_PRIORITY_HIGH",
		"content": "Command exited with status 0.",
	})
	agy.writeJSON(rootID+"/.system_generated/messages/read.json", map[string]bool{"progress": true, "done": true})
	agy.appendSteps(rootID,
		map[string]any{
			"step_index": 55, "type": "SYSTEM_MESSAGE", "status": "DONE",
			"content": "<SYSTEM_MESSAGE>\n[Message] sender=" + cmdTask + " priority=MESSAGE_PRIORITY_HIGH content=Command exited with status 0.\n</SYSTEM_MESSAGE>",
		},
		map[string]any{
			"step_index": 56, "type": "PLANNER_RESPONSE", "status": "DONE",
			"content": "Build succeeded.",
		},
	)
	poll(t, children)
	if children.Busy() {
		t.Fatalf("Busy() = true after terminal completion message cleared timers: tasks=%v", children.tasks)
	}
}

func TestChildrenUntrackedSenderCancelsAnyTimerOnly(t *testing.T) {
	t.Parallel()
	agy := newProfile(t)
	children, err := NewChildren(agy.dir, rootID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = children.Close() })

	anyTimer := rootID + "/task-60"
	specificTimer := rootID + "/task-61"

	agy.appendSteps(rootID,
		map[string]any{
			"step_index": 59, "type": "PLANNER_RESPONSE", "status": "DONE",
			"tool_calls": []map[string]any{
				{"name": "schedule", "args": map[string]any{"DurationSeconds": "300", "Prompt": `"Any"`, "TimerCondition": `"any"`}},
				{"name": "schedule", "args": map[string]any{"DurationSeconds": "300", "Prompt": `"Specific"`, "TimerCondition": `"` + childID + `"`}},
			},
		},
		map[string]any{
			"step_index": 60, "type": "GENERIC", "status": "RUNNING",
			"content": "Tool is running as a background task with task id: " + anyTimer,
		},
		map[string]any{
			"step_index": 61, "type": "GENERIC", "status": "RUNNING",
			"content": "Tool is running as a background task with task id: " + specificTimer,
		},
	)
	poll(t, children)

	// An untracked sender (e.g. a prior-turn subagent) cancels TimerCondition="any"
	// without cancelling a timer bound to a different sender.
	agy.writeJSON(rootID+"/.system_generated/messages/untracked.json", map[string]any{
		"sender": olderID, "priority": "MESSAGE_PRIORITY_HIGH", "content": "Late note",
	})
	agy.writeJSON(rootID+"/.system_generated/messages/read.json", map[string]bool{"untracked": true})
	poll(t, children)

	if children.tasks[anyTimer] {
		t.Fatalf("TimerCondition=any stayed active after untracked sender message: tasks=%v", children.tasks)
	}
	if !children.tasks[specificTimer] {
		t.Fatalf("TimerCondition=%s was cleared by unrelated sender %s: tasks=%v", childID, olderID, children.tasks)
	}
}
