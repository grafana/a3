package proc

// Grafana-local patch tests; not in upstream github.com/grafana/a3.

import "testing"

func TestDescendantsOfWalksEveryLevelOnce(t *testing.T) {
	table := []processEntry{
		{ref: ProcessRef{PID: 10, Start: 1}, ppid: 1},
		{ref: ProcessRef{PID: 11, Start: 2}, ppid: 10},
		{ref: ProcessRef{PID: 12, Start: 3}, ppid: 11},
		{ref: ProcessRef{PID: 13, Start: 4}, ppid: 10},
		{ref: ProcessRef{PID: 20, Start: 5}, ppid: 1},
	}
	got := descendantsOf(table, 10)
	want := map[ProcessRef]bool{{PID: 11, Start: 2}: true, {PID: 12, Start: 3}: true, {PID: 13, Start: 4}: true}
	if len(got) != len(want) {
		t.Fatalf("descendants = %v, want the 3 below 10", got)
	}
	for _, ref := range got {
		if !want[ref] {
			t.Fatalf("descendants = %v, want only the ones below 10", got)
		}
	}
	if len(descendantsOf(table, 99)) != 0 {
		t.Fatal("a process with no children has no descendants")
	}
}
