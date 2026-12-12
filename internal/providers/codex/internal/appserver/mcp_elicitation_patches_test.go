package codexapp

// Grafana-local patch tests; not in upstream github.com/grafana/a3: a Codex MCP
// elicitation is an approval, as in the reference app.

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// toolApproval is the request Codex sends before it calls a user MCP tool in
// a mode that asks (codex-rs/core/src/mcp_tool_call.rs).
const toolApproval = `{"id":9,"method":"mcpServer/elicitation/request","params":{"serverName":"appmcp","threadId":"","turnId":"t1",` +
	`"mode":"form","message":"Allow the appmcp MCP server to run tool \"show_counter\"?","requestedSchema":{"type":"object","properties":{}},` +
	`"_meta":{"codex_approval_kind":"mcp_tool_call","persist":["session","always"],"tool_name":"show_counter"}}}`

func elicitationReply(t *testing.T, stdin *bytes.Buffer) map[string]any {
	t.Helper()
	var reply struct {
		ID     int            `json:"id"`
		Result map[string]any `json:"result"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(stdin.Bytes()), &reply); err != nil {
		t.Fatalf("decode result %q: %v", stdin.String(), err)
	}
	if reply.ID != 9 {
		t.Fatalf("result id = %d, want 9", reply.ID)
	}
	return reply.Result
}

func TestAnMCPToolApprovalIsAPermissionPrompt(t *testing.T) {
	interaction, _ := captureUserInput(t, toolApproval)
	if interaction.Kind != "permission" || interaction.Title != "Approve MCP tool" {
		t.Fatalf("interaction = %q %q, want an MCP tool permission", interaction.Kind, interaction.Title)
	}
	if interaction.Prompt != `Allow the appmcp MCP server to run tool "show_counter"?` {
		t.Errorf("prompt = %q", interaction.Prompt)
	}
	var ids []string
	for _, choice := range interaction.Choices {
		ids = append(ids, choice.ID+"="+choice.PermissionEffect)
	}
	want := "accept=allow_once acceptForSession=allow_session acceptAlways=allow_always decline=deny_once cancel="
	if got := strings.Join(ids, " "); got != want {
		t.Errorf("choices = %s, want %s", got, want)
	}
}

func TestAnMCPToolApprovalAnswersAsCodexReadsIt(t *testing.T) {
	for choice, want := range map[string]string{
		"accept":           `{"action":"accept"}`,
		"acceptForSession": `{"_meta":{"persist":"session"},"action":"accept"}`,
		"acceptAlways":     `{"_meta":{"persist":"always"},"action":"accept"}`,
		"decline":          `{"action":"decline"}`,
	} {
		t.Run(choice, func(t *testing.T) {
			interaction, stdin := captureUserInput(t, toolApproval)
			if err := interaction.Respond(t.Context(), Response{ChoiceIDs: []string{choice}}); err != nil {
				t.Fatalf("Respond() error = %v", err)
			}
			got, _ := json.Marshal(elicitationReply(t, stdin))
			if string(got) != want {
				t.Errorf("result = %s, want %s", got, want)
			}
		})
	}
}

func TestAnMCPApprovalOffersOnlyTheLastingChoicesCodexAllows(t *testing.T) {
	line := `{"id":9,"method":"mcpServer/elicitation/request","params":{"serverName":"appmcp","threadId":"","mode":"form",` +
		`"message":"Allow?","requestedSchema":{"type":"object","properties":{}},"_meta":{"codex_approval_kind":"mcp_tool_call","persist":"session"}}}`
	interaction, _ := captureUserInput(t, line)
	for _, choice := range interaction.Choices {
		if choice.ID == "acceptAlways" {
			t.Fatal("Always allow is offered, but Codex allows only a session approval")
		}
	}
}

func TestAServersFormIsAnsweredWithItsDefaults(t *testing.T) {
	line := `{"id":9,"method":"mcpServer/elicitation/request","params":{"serverName":"deploy","threadId":"","mode":"form","message":"Deploy to which region?",` +
		`"requestedSchema":{"type":"object","properties":{"region":{"type":"string","default":"eu"},"note":{"type":"string"}},"required":["region"]}}}`
	interaction, stdin := captureUserInput(t, line)
	if interaction.Title != "Approve MCP request" {
		t.Errorf("title = %q", interaction.Title)
	}
	if err := interaction.Respond(t.Context(), Response{ChoiceIDs: []string{"accept"}}); err != nil {
		t.Fatalf("Respond() error = %v", err)
	}
	got, _ := json.Marshal(elicitationReply(t, stdin))
	if want := `{"action":"accept","content":{"region":"eu"}}`; string(got) != want {
		t.Errorf("result = %s, want %s", got, want)
	}
}

func TestAnElicitationNoOneCanAnswerHereIsCancelled(t *testing.T) {
	for name, line := range map[string]string{
		"a url elicitation": `{"id":9,"method":"mcpServer/elicitation/request","params":{"serverName":"s","threadId":"","mode":"url",` +
			`"elicitationId":"e1","message":"Sign in","url":"https://example.com"}}`,
		"a required field without a default": `{"id":9,"method":"mcpServer/elicitation/request","params":{"serverName":"s","threadId":"","mode":"form",` +
			`"message":"Name?","requestedSchema":{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			var stdin bytes.Buffer
			var asked bool
			runtime := New(&stdin, Config{}, Callbacks{Interaction: func(Interaction) { asked = true }})
			runtime.HandleLine(line)
			if asked {
				t.Fatal("the user was asked")
			}
			got, _ := json.Marshal(elicitationReply(t, &stdin))
			if string(got) != `{"action":"cancel"}` {
				t.Errorf("result = %s, want a cancel", got)
			}
		})
	}
}
