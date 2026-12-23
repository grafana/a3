package codexapp

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAChatGPTAppCallIsNamedByItsAppContext(t *testing.T) {
	var value item
	// The shape of a real codex app-server item, with made-up IDs.
	err := json.Unmarshal([]byte(`{"type":"mcpToolCall","id":"call_1","server":"codex_apps","tool":"slack.slack_search_channels",`+
		`"status":"completed","arguments":{"query":"grafana"},"appContext":{"connectorId":"asdk_app_1","linkId":"link_1",`+
		`"resourceUri":null,"appName":"Slack","actionName":"slack_search_channels"}}`), &value)
	if err != nil {
		t.Fatal(err)
	}
	call := mcpCallOf(value)
	if call.Server != "codex_apps" || call.Tool != "slack.slack_search_channels" {
		t.Fatalf("the call keeps the names Codex calls it by: %+v", call)
	}
	if call.ServerTitle != "Slack" || call.Title != "slack_search_channels" {
		t.Fatalf("got %+v", call)
	}

	value.AppContext.AppName = strings.Repeat("x", 161)
	if long := mcpCallOf(value); long.ServerTitle != "" || long.Title != "slack_search_channels" {
		t.Fatalf("a name over 160 bytes is left out: %+v", long)
	}

	value.AppContext = nil
	if plain := mcpCallOf(value); plain.ServerTitle != "" || plain.Title != "" {
		t.Fatalf("a call without an app context has no titles: %+v", plain)
	}
}
