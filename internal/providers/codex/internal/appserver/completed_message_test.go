package codexapp

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
)

func TestCompletedAgentMessageText(t *testing.T) {
	for _, tc := range []struct {
		name   string
		deltas []string
		text   string
		want   []string
	}{
		{name: "no deltas", text: "Hello", want: []string{"Hello"}},
		{name: "streamed", deltas: []string{"Hel", "lo"}, text: "Hello", want: []string{"Hel", "lo"}},
		{name: "partial stream is not replayed", deltas: []string{"Hel"}, text: "Hello", want: []string{"Hel"}},
		{name: "empty delta", deltas: []string{""}, text: "Hello", want: []string{"Hello"}},
		{name: "empty completion"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			runtime := New(&bytes.Buffer{}, Config{}, Callbacks{Text: func(event Text) {
				if event.ID != "message" {
					t.Fatalf("text ID = %q", event.ID)
				}
				got = append(got, event.Delta)
			}})
			send := func(method string, params any) {
				t.Helper()
				line, err := json.Marshal(map[string]any{"method": method, "params": params})
				if err != nil {
					t.Fatal(err)
				}
				runtime.HandleLine(string(line))
			}
			for _, delta := range tc.deltas {
				send("item/agentMessage/delta", map[string]any{"threadId": "root", "itemId": "message", "delta": delta})
			}
			for range 2 {
				send("item/completed", map[string]any{"threadId": "root", "item": map[string]any{"id": "message", "type": "agentMessage", "text": tc.text}})
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("text = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestCompletedAgentMessageTextPrecedesCommentaryEnd(t *testing.T) {
	var got []string
	runtime := New(&bytes.Buffer{}, Config{}, Callbacks{
		Text:    func(event Text) { got = append(got, "text:"+event.ThreadID+":"+event.Delta) },
		TextEnd: func(event Text) { got = append(got, "end:"+event.ThreadID) },
	})
	for _, line := range []string{
		`{"method":"item/started","params":{"threadId":"child","item":{"id":"same","type":"agentMessage","text":"Ignore started text"}}}`,
		`{"method":"item/agentMessage/delta","params":{"threadId":"root","itemId":"same","delta":"Root"}}`,
		`{"method":"item/completed","params":{"threadId":"child","item":{"id":"same","type":"agentMessage","text":"Child","phase":"commentary"}}}`,
	} {
		runtime.HandleLine(line)
	}
	want := []string{"text:root:Root", "text:child:Child", "end:child"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("callbacks = %#v, want %#v", got, want)
	}
}

func TestCompletedAgentMessageMatchesImplicitRootThread(t *testing.T) {
	var got []string
	runtime := New(&bytes.Buffer{}, Config{}, Callbacks{Text: func(event Text) { got = append(got, event.Delta) }})
	for _, line := range []string{
		`{"method":"thread/started","params":{"thread":{"id":"root"}}}`,
		`{"method":"item/agentMessage/delta","params":{"itemId":"message","delta":"Hello"}}`,
		`{"method":"item/completed","params":{"threadId":"root","item":{"id":"message","type":"agentMessage","text":"Hello"}}}`,
	} {
		runtime.HandleLine(line)
	}
	if !reflect.DeepEqual(got, []string{"Hello"}) {
		t.Fatalf("text = %#v, want one Hello", got)
	}
}

func TestCompletedAgentMessageAfterTurnSettlesDoesNotReplay(t *testing.T) {
	var got []string
	runtime := New(&bytes.Buffer{}, Config{}, Callbacks{Text: func(event Text) { got = append(got, event.Delta) }})
	line := `{"method":"item/completed","params":{"item":{"id":"message","type":"agentMessage","text":"Hello"}}}`
	runtime.HandleLine(line)
	runtime.HandleLine(`{"method":"turn/completed","params":{"turn":{"status":"completed"}}}`)
	runtime.HandleLine(line)
	if !reflect.DeepEqual(got, []string{"Hello"}) {
		t.Fatalf("text = %#v, want one Hello", got)
	}
}

func TestCompletedAsyncAgentMessageEmitsQuestionsAndEndsBlock(t *testing.T) {
	var events []string
	var threads []Thread
	runtime := New(&bytes.Buffer{}, Config{}, Callbacks{
		Thread:  func(thread Thread) { threads = append(threads, thread) },
		Text:    func(event Text) { events = append(events, "text:"+event.ThreadID+":"+event.ID+"="+event.Delta) },
		TextEnd: func(event Text) { events = append(events, "end:"+event.ThreadID+":"+event.ID) },
	})
	runtime.HandleLine(`{"jsonrpc":"2.0","id":2,"result":{"thread":{"id":"root"}}}`)

	for _, line := range []string{
		// Async mid-turn message with no deltas: emits text before TextEnd even without commentary phase.
		`{"jsonrpc":"2.0","method":"item/completed","params":{"threadId":"root","item":{"id":"m1","type":"agentMessage","text":"Blocked: need deploy target.","delivery":"async"}}}`,
		// Async message with structured questions not repeated in text.
		`{"jsonrpc":"2.0","method":"item/completed","params":{"threadId":"root","item":{"id":"m2","type":"agentMessage","text":"Need a choice.","delivery":"async","questions":[{"title":"Target environment?","options":["staging","prod"]}]}}}`,
		// Async message with short option names that appear as substrings in prose still shows all options.
		`{"jsonrpc":"2.0","method":"item/completed","params":{"threadId":"root","item":{"id":"m3","type":"agentMessage","text":"None of the jobs ran.","delivery":"async","questions":[{"title":"Retry now?","options":["Yes","No"]}]}}}`,
		// Async message whose text equals the question title omits the duplicate title and appends its options.
		`{"jsonrpc":"2.0","method":"item/completed","params":{"threadId":"root","item":{"id":"m4","type":"agentMessage","text":"Target environment?","delivery":"async","questions":[{"title":"Target environment?","options":["staging","prod"]}]}}}`,
		// Async message with empty text and only structured questions emits the questions without leading blank lines.
		`{"jsonrpc":"2.0","method":"item/completed","params":{"threadId":"root","item":{"id":"m5","type":"agentMessage","text":"","delivery":"async","questions":[{"title":"Continue?","options":["Yes","No"]}]}}}`,
		// Child thread async message announces the child thread, tags ThreadID, and ends the block.
		`{"jsonrpc":"2.0","method":"item/completed","params":{"threadId":"child-1","item":{"id":"m6","type":"agentMessage","text":"Child blocker.","delivery":"async"}}}`,
	} {
		runtime.HandleLine(line)
	}

	want := []string{
		"text::m1=Blocked: need deploy target.",
		"end::m1",
		"text::m2=Need a choice.\n\nTarget environment?\n- staging\n- prod",
		"end::m2",
		"text::m3=None of the jobs ran.\n\nRetry now?\n- Yes\n- No",
		"end::m3",
		"text::m4=Target environment?\n\n- staging\n- prod",
		"end::m4",
		"text::m5=Continue?\n- Yes\n- No",
		"end::m5",
		"text:child-1:m6=Child blocker.",
		"end:child-1:m6",
	}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("events =\n%#v\nwant\n%#v", events, want)
	}
	if len(threads) != 1 || threads[0].ID != "child-1" {
		t.Fatalf("threads = %+v, want child-1 announced", threads)
	}
}
