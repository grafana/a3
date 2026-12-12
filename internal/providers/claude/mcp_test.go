package claude

import (
	"testing"
)

func TestAnMCPToolCallCarriesItsServerToolArgumentsAndResult(t *testing.T) {
	use := Parse(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"mcp__appmcp__show_counter","input":{"start":1}}]},"session_id":"s1"}`)
	if len(use.Activities) != 1 || use.Activities[0].MCP == nil {
		t.Fatalf("no MCP call: %+v", use.Activities)
	}
	call := use.Activities[0].MCP
	if call.Server != "appmcp" || call.Tool != "show_counter" || string(call.Arguments) != `{"start":1}` {
		t.Fatalf("got %+v", call)
	}
	result := Parse(`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"text","text":"42"}]}]},"session_id":"s1"}`)
	if len(result.Activities) != 1 || result.Activities[0].MCP == nil {
		t.Fatalf("no result: %+v", result.Activities)
	}
	if got := string(result.Activities[0].MCP.Result); got != `{"content":[{"text":"42","type":"text"}],"isError":false}` {
		t.Fatalf("got %s", got)
	}
	plain := Parse(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t2","name":"Bash","input":{"command":"ls"}}]},"session_id":"s1"}`)
	if plain.Activities[0].MCP != nil {
		t.Fatal("a Bash call is no MCP call")
	}
}

func TestAnMCPToolCallTakesItsNamesAndIconFromToolUseMeta(t *testing.T) {
	use := Parse(`{"type":"assistant","message":{"role":"assistant","content":[` +
		`{"type":"tool_use","id":"t1","name":"mcp__claude_ai_Firecrawl__firecrawl_scrape","input":{}},` +
		`{"type":"tool_use","id":"t2","name":"mcp__claude_ai_Firecrawl__firecrawl_map","input":{}},` +
		`{"type":"tool_use","id":"u3","name":"Bash","input":{"command":"ls"}}]},` +
		`"tool_use_meta":[` +
		`{"id":"t1","display_name":"Firecrawl  scrape","server_display_name":"Firecrawl","icon_url":"https://www.google.com/s2/favicons?domain=firecrawl.dev&sz=64"},` +
		`{"id":"t2","display_name":"Firecrawl map","icon_url":"javascript:alert(1)"},` +
		`{"id":"u3","display_name":"Shell"}],"session_id":"s1"}`)
	if len(use.Activities) != 3 {
		t.Fatalf("got %+v", use.Activities)
	}
	scrape := use.Activities[0].MCP
	if scrape.Title != "Firecrawl scrape" || scrape.ServerTitle != "Firecrawl" ||
		scrape.IconURL != "https://www.google.com/s2/favicons?domain=firecrawl.dev&sz=64" {
		t.Fatalf("got %+v", scrape)
	}
	if mapCall := use.Activities[1].MCP; mapCall.Title != "Firecrawl map" || mapCall.ServerTitle != "" || mapCall.IconURL != "" {
		t.Fatalf("an icon that is no https URL is left out: %+v", mapCall)
	}
	if use.Activities[2].MCP != nil {
		t.Fatal("a Bash call is no MCP call")
	}
}
