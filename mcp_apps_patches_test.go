package a3

import (
	"testing"
)

func TestAToolsViewIsReadFromEitherCLIsStatus(t *testing.T) {
	claude := `{"mcpServers":[{"name":"appmcp","tools":[{"name":"other"},{"name":"show_counter","_meta":{"ui":{"resourceUri":"ui://appmcp/counter.html"}}}]}]}`
	codex := `{"data":[{"name":"appmcp","tools":{"show_counter":{"name":"show_counter","_meta":{"ui/resourceUri":"ui://appmcp/old.html"}}}}],"nextCursor":null}`
	for raw, want := range map[string]string{claude: "ui://appmcp/counter.html", codex: "ui://appmcp/old.html"} {
		got, err := toolResource([]byte(raw), "appmcp", "show_counter")
		if err != nil || got != want {
			t.Fatalf("got %q, %v; want %q", got, err, want)
		}
	}
	if got, _ := toolResource([]byte(claude), "appmcp", "other"); got != "" {
		t.Fatalf("a tool without a view: got %q", got)
	}
}
