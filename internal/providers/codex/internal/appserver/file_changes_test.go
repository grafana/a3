package codexapp

import (
	"encoding/json"
	"testing"
)

func TestFileChangeItemsCarryTheirDiff(t *testing.T) {
	var value item
	if err := json.Unmarshal([]byte(`{"id":"fc1","type":"fileChange","status":"completed","changes":[
		{"path":"a.txt","kind":{"type":"add"},"diff":"hello\n"},
		{"path":"b.go","kind":{"type":"update","move_path":null},"diff":"@@ -1 +1 @@\n-x\n+y\n"}
	]}`), &value); err != nil {
		t.Fatal(err)
	}
	event, ok := normalizeItem(value, true)
	if !ok {
		t.Fatal("not an activity")
	}
	want := "--- /dev/null\n+++ b/a.txt\n@@ -0,0 +1,1 @@\n+hello\n--- a/b.go\n+++ b/b.go\n@@ -1 +1 @@\n-x\n+y\n"
	if event.Kind != "file-change" || event.Diff != want {
		t.Fatalf("event = %+v\nwant diff %q", event, want)
	}
}
