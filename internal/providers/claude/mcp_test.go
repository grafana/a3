package claude

import "testing"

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
