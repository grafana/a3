package cursorsdk

import (
	"encoding/json"
	"testing"
)

func TestAFinishedCursorEditCarriesItsDiff(t *testing.T) {
	call := toolCall{Type: toolEdit, Args: json.RawMessage(`{"path":"/w/a.go"}`), Result: &toolResult{
		Status: "success", Value: json.RawMessage(`{"linesAdded":1,"linesRemoved":1,"diffString":"@@ -1 +1 @@\n-a\n+b"}`),
	}}
	if got, want := toolActivity("e1", call, true).Diff, "--- a//w/a.go\n+++ b//w/a.go\n@@ -1 +1 @@\n-a\n+b\n"; got != want {
		t.Fatalf("diff = %q, want %q", got, want)
	}
	if got := toolActivity("e1", call, false).Diff; got != "" {
		t.Fatalf("a running edit has no diff yet, got %q", got)
	}
}
