package codexapp

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

func TestRPCConnectionCorrelatesOutOfOrderResponsesAroundNotifications(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	got := []string{}
	connection := newRPCConnection(&stdin, rpcConnectionCallbacks{
		Notification: func(method string, _ json.RawMessage) {
			got = append(got, "notification:"+method)
		},
	})
	firstID, err := connection.request("first/read", map[string]any{"value": 1}, func(response rpcResponse) error {
		got = append(got, "first:"+string(response.Result))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	secondID, err := connection.request("second/read", map[string]any{"value": 2}, func(response rpcResponse) error {
		got = append(got, "second:"+string(response.Result))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if firstID != 1 || secondID != 2 {
		t.Fatalf("request IDs = %d, %d; want 1, 2", firstID, secondID)
	}

	connection.handleLine(`{"id":2,"result":{"value":"two"}}`)
	connection.handleLine(`{"method":"thread/started","params":{"thread":{"id":"thread-1"}}}`)
	connection.handleLine(`{"id":1,"result":{"value":"one"}}`)

	want := []string{
		`second:{"value":"two"}`,
		"notification:thread/started",
		`first:{"value":"one"}`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("callbacks = %#v, want %#v", got, want)
	}
	lines := rpcLines(t, stdin.String())
	if lines[0]["id"] != float64(1) || lines[1]["id"] != float64(2) {
		t.Fatalf("written request IDs = %#v", lines)
	}
}

func TestRPCConnectionCallbackCanIssueNextRequest(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	connection := newRPCConnection(&stdin, rpcConnectionCallbacks{})
	_, err := connection.request("first/read", nil, func(rpcResponse) error {
		_, requestErr := connection.request("second/read", nil, nil)
		return requestErr
	})
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	go func() {
		connection.handleLine(`{"id":1,"result":{}}`)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("response callback deadlocked while issuing the next request")
	}

	lines := rpcLines(t, stdin.String())
	if len(lines) != 2 || lines[1]["id"] != float64(2) || lines[1]["method"] != "second/read" {
		t.Fatalf("written requests = %#v, want correlated follow-up", lines)
	}
}

func TestRPCConnectionRoutesJSONRPCErrorsToMatchingRequest(t *testing.T) {
	t.Parallel()

	var got rpcResponse
	var protocolErr error
	connection := newRPCConnection(&bytes.Buffer{}, rpcConnectionCallbacks{
		Error: func(err error) { protocolErr = err },
	})
	_, err := connection.request("skills/list", nil, func(response rpcResponse) error {
		got = response
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	connection.handleLine(`{"id":1,"error":{"code":-32601,"message":"method not found","data":{"method":"skills/list"}}}`)

	if protocolErr != nil {
		t.Fatalf("protocol error = %v, want request callback to handle JSON-RPC error", protocolErr)
	}
	if got.Error == nil || got.Error.Code != -32601 || got.Error.Message != "method not found" {
		t.Fatalf("response error = %#v", got.Error)
	}
	if string(got.Error.Data) != `{"method":"skills/list"}` {
		t.Fatalf("response error data = %s", got.Error.Data)
	}
}

func TestRPCConnectionRejectsUnknownResponsesAndServerRequests(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		line string
		want string
	}{
		{name: "unknown response", line: `{"id":99,"result":{}}`, want: "unknown codex app-server response id 99"},
		{name: "server request", line: `{"id":7,"method":"tool/requestUserInput","params":{}}`, want: `unsupported codex app-server request "tool/requestUserInput"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got error
			connection := newRPCConnection(&bytes.Buffer{}, rpcConnectionCallbacks{
				Error: func(err error) { got = err },
			})
			connection.handleLine(tt.line)
			if got == nil || got.Error() != tt.want {
				t.Fatalf("error = %v, want %q", got, tt.want)
			}
		})
	}
}
