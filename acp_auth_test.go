package a3

// Grafana-local patch tests; not in upstream github.com/grafana/a3.

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const fakeCursorEnv = "A3_FAKE_CURSOR_ACP"

// TestFakeCursorACPHelper is not a test. Run with fakeCursorEnv set to a
// file, it stands in for `cursor-agent acp` without a usable stored sign-in:
// it refuses sessions, and its cursor_login writes to the file whether it
// would open the browser, as Cursor's does unless NO_OPEN_BROWSER is set.
func TestFakeCursorACPHelper(t *testing.T) {
	out := os.Getenv(fakeCursorEnv)
	if out == "" {
		return
	}
	reply := func(id json.RawMessage, body string) {
		fmt.Printf(`{"jsonrpc":"2.0","id":%s,%s}`+"\n", id, body)
	}
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	for scanner.Scan() {
		var message struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &message); err != nil || message.Method == "" {
			continue
		}
		switch message.Method {
		case "initialize":
			reply(message.ID, `"result":{"protocolVersion":1,"agentCapabilities":{},"authMethods":[{"id":"cursor_login","name":"Cursor Login"}]}`)
		case "session/new":
			reply(message.ID, `"error":{"code":-32000,"message":"Authentication required"}`)
		case "authenticate":
			opened := "browser"
			if os.Getenv("NO_OPEN_BROWSER") != "" {
				opened = "no browser"
			}
			if err := os.WriteFile(out, []byte(opened), 0o600); err != nil {
				os.Exit(2)
			}
			reply(message.ID, `"error":{"code":-32602,"message":"Failed to open browser for login"}`)
		default:
			reply(message.ID, `"error":{"code":-32601,"message":"Method not found"}`)
		}
	}
	os.Exit(0)
}

func TestOnlyACursorRunTheUserStartsCanOpenTheBrowserToSignIn(t *testing.T) {
	t.Setenv("NO_OPEN_BROWSER", "")
	cases := map[string]struct {
		run  func(client *Client, req Request) error
		want string
	}{
		"a describe, such as a model read": {
			run: func(client *Client, req Request) error {
				_, err := client.DescribeSession(t.Context(), req)
				return err
			},
			want: "no browser",
		},
		"a chat turn": {
			run: func(client *Client, req Request) error {
				req.Prompt = "Hi"
				conversation, err := client.Start(t.Context(), req)
				if err != nil {
					return err
				}
				for range conversation.Stream(t.Context()) {
				}
				_, err = conversation.Wait(t.Context())
				return err
			},
			want: "browser",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			opened := filepath.Join(dir, "opened")
			client := New()
			t.Cleanup(func() { _ = client.Close() })
			// The test binary stands in for cursor-agent; it ignores the "acp"
			// that follows the extra args.
			err := tc.run(client, Request{
				Provider: Cursor, CommandPath: os.Args[0], ExtraArgs: []string{"-test.run=^TestFakeCursorACPHelper$"},
				Workdir: dir, Env: []string{fakeCursorEnv + "=" + opened},
			})
			if err == nil || !strings.Contains(err.Error(), "Authentication required") {
				t.Fatalf("err = %v, want the agent's refusal", err)
			}
			got, readErr := os.ReadFile(opened)
			if readErr != nil {
				t.Fatalf("cursor_login was not sent: %v", readErr)
			}
			if string(got) != tc.want {
				t.Errorf("cursor_login ran with %q, want %q", got, tc.want)
			}
		})
	}
}
