package providers

import (
	"strings"
	"testing"
)

func TestEditDiffAlignsTheKeptLines(t *testing.T) {
	got := EditDiff("/w/app.go", [2]string{"a\nb\nc\n", "a\nB\nc\nd\n"})
	want := "--- a//w/app.go\n+++ b//w/app.go\n@@ -1,3 +1,4 @@\n a\n-b\n+B\n c\n+d\n"
	if got != want {
		t.Fatalf("EditDiff:\n%s\nwant:\n%s", got, want)
	}
}

func TestAddedAndUpdatedFileDiffs(t *testing.T) {
	if got, want := AddedFileDiff("new.txt", "one\ntwo\n"), "--- /dev/null\n+++ b/new.txt\n@@ -0,0 +1,2 @@\n+one\n+two\n"; got != want {
		t.Fatalf("AddedFileDiff = %q, want %q", got, want)
	}
	if got, want := DeletedFileDiff("old.txt", "x"), "--- a/old.txt\n+++ /dev/null\n@@ -1,1 +0,0 @@\n-x\n"; got != want {
		t.Fatalf("DeletedFileDiff = %q, want %q", got, want)
	}
	hunks := "@@ -1 +1 @@\n-a\n+b"
	if got, want := UpdatedFileDiff("f.go", hunks), "--- a/f.go\n+++ b/f.go\n"+hunks+"\n"; got != want {
		t.Fatalf("UpdatedFileDiff = %q, want %q", got, want)
	}
	withHeader := "--- a/f.go\n+++ b/f.go\n" + hunks
	if got := UpdatedFileDiff("f.go", withHeader); got != withHeader+"\n" {
		t.Fatalf("a diff with its own header keeps it, got %q", got)
	}
	if Bounded(strings.Repeat("x", MaxFileDiffBytes+1)) != "" {
		t.Fatal("a diff over the bound is left out")
	}
}
