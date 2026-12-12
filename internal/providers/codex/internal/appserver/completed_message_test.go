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
