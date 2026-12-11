package claude

import "testing"

func TestEditCallsCarryTheirWholeDiff(t *testing.T) {
	long := make([]byte, 4000)
	for i := range long {
		long[i] = 'x'
	}
	activity := toolActivity("edit-1", "Edit", map[string]any{"file_path": "/w/a.go", "old_string": "a", "new_string": string(long)}, "running")
	if want := "--- a//w/a.go\n+++ b//w/a.go\n@@ -1,1 +1,1 @@\n-a\n+" + string(long) + "\n"; activity.Diff != want {
		t.Fatalf("the diff comes from the whole input, not the cut detail: %q", activity.Diff[:80])
	}
	if got := toolActivity("command-1", "Bash", map[string]any{"command": "ls"}, "running").Diff; got != "" {
		t.Fatalf("a command has no diff, got %q", got)
	}
	multi := toolActivity("multi-edit-1", "MultiEdit", map[string]any{"file_path": "f", "edits": []any{
		map[string]any{"old_string": "a", "new_string": "b"},
	}}, "running")
	if want := "--- a/f\n+++ b/f\n@@ -1,1 +1,1 @@\n-a\n+b\n"; multi.Diff != want {
		t.Fatalf("MultiEdit diff = %q", multi.Diff)
	}
}
