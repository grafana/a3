// Test overview:
//
// System under test: the experimental terminal view wrapper around an interactive child process.
// These tests exercise snapshots, scrollback, resizing, stdin forwarding, subscriber updates, close semantics, and JSON round trips.
// The suite protects terminal session state from regressions in process IO and viewport handling.

package termview_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/grafana/a3/exp/termview"
)

// ptyAvailable reports whether we can open a PTY on this platform. Tests skip
// gracefully when PTYs are unavailable (e.g. some sandboxes), but they should
// run on Linux CI.
func ptyAvailable(t *testing.T) {
	t.Helper()
	if !termview.PTYAvailable() {
		t.Skip("PTY not available on this platform")
	}
}

// rowText returns the text of a single row of a snapshot, trimmed of trailing
// blank cells, for easy assertions.
func rowText(s termview.Snapshot, y int) string {
	if y < 0 || y >= len(s.Rows) {
		return ""
	}
	var b strings.Builder
	for _, c := range s.Rows[y].Cells {
		if c.Rune == 0 {
			b.WriteByte(' ')
		} else {
			b.WriteRune(c.Rune)
		}
	}
	return strings.TrimRight(b.String(), " ")
}

// waitForRow polls snapshots until the predicate is satisfied or the timeout
// elapses. It avoids hard sleeps and keeps tests fast and non-flaky.
func waitForRow(t *testing.T, v *termview.View, want func(termview.Snapshot) bool) termview.Snapshot {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		s := v.Snapshot()
		if want(s) {
			return s
		}
		time.Sleep(10 * time.Millisecond)
	}
	s := v.Snapshot()
	if want(s) {
		return s
	}
	t.Fatalf("timed out waiting for expected snapshot; last:\n%s", dump(s))
	return s
}

func dump(s termview.Snapshot) string {
	var b strings.Builder
	for y := range s.Rows {
		b.WriteString(rowText(s, y))
		b.WriteByte('\n')
	}
	return b.String()
}

func TestSnapshotRendersText(t *testing.T) {
	ptyAvailable(t)
	v, cleanup, err := termview.New(context.Background(), termview.Config{
		Command: "/bin/sh",
		Args:    []string{"-c", "printf 'hello\\r\\nworld'"},
		Cols:    20,
		Rows:    5,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer cleanup()

	s := waitForRow(t, v, func(s termview.Snapshot) bool {
		return rowText(s, 0) == "hello" && rowText(s, 1) == "world"
	})

	if s.Cols != 20 || s.Rows[0].Cells == nil {
		t.Fatalf("unexpected size cols=%d rows=%d", s.Cols, len(s.Rows))
	}
	if len(s.Rows) != 5 {
		t.Fatalf("want 5 rows, got %d", len(s.Rows))
	}
}

func TestScrollbackCapturesOldLines(t *testing.T) {
	ptyAvailable(t)
	// Emit more lines than the screen height; older lines must land in
	// scrollback rather than being lost.
	v, cleanup, err := termview.New(context.Background(), termview.Config{
		Command:    "/bin/sh",
		Args:       []string{"-c", "for i in 1 2 3 4 5 6 7 8; do printf 'line%d\\r\\n' $i; done"},
		Cols:       20,
		Rows:       3,
		Scrollback: 100,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer cleanup()

	s := waitForRow(t, v, func(s termview.Snapshot) bool {
		return len(s.Scrollback) >= 5
	})

	// The earliest lines should be present in scrollback.
	var got []string
	for _, row := range s.Scrollback {
		var b strings.Builder
		for _, c := range row.Cells {
			if c.Rune == 0 {
				b.WriteByte(' ')
			} else {
				b.WriteRune(c.Rune)
			}
		}
		got = append(got, strings.TrimRight(b.String(), " "))
	}
	joined := strings.Join(got, "|")
	for _, want := range []string{"line1", "line2", "line3"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("scrollback missing %q; got %q", want, joined)
		}
	}
}

func TestResizeChangesSize(t *testing.T) {
	ptyAvailable(t)
	v, cleanup, err := termview.New(context.Background(), termview.Config{
		Command: "/bin/sh",
		Args:    []string{"-c", "sleep 2"},
		Cols:    20,
		Rows:    5,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer cleanup()

	if err := v.Resize(40, 10); err != nil {
		t.Fatalf("Resize: %v", err)
	}
	s := waitForRow(t, v, func(s termview.Snapshot) bool {
		return s.Cols == 40 && len(s.Rows) == 10
	})
	if s.Cols != 40 || len(s.Rows) != 10 {
		t.Fatalf("resize not applied: cols=%d rows=%d", s.Cols, len(s.Rows))
	}
}

func TestInputIsForwarded(t *testing.T) {
	ptyAvailable(t)
	// cat echoes back what we write; the PTY echo plus cat output should show
	// our text on screen.
	v, cleanup, err := termview.New(context.Background(), termview.Config{
		Command: "/bin/cat",
		Cols:    20,
		Rows:    5,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer cleanup()

	if _, err := v.Write([]byte("ping\r")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	waitForRow(t, v, func(s termview.Snapshot) bool {
		for y := range s.Rows {
			if strings.Contains(rowText(s, y), "ping") {
				return true
			}
		}
		return false
	})
}

func TestSubscribeReceivesUpdates(t *testing.T) {
	ptyAvailable(t)
	v, cleanup, err := termview.New(context.Background(), termview.Config{
		Command: "/bin/sh",
		Args:    []string{"-c", "printf 'tick'"},
		Cols:    20,
		Rows:    5,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer cleanup()

	updates, unsub := v.Subscribe()
	defer unsub()

	select {
	case s := <-updates:
		_ = s
	case <-time.After(3 * time.Second):
		t.Fatal("did not receive a subscription update")
	}
}

func TestCloseTearsDownProcess(t *testing.T) {
	ptyAvailable(t)
	v, cleanup, err := termview.New(context.Background(), termview.Config{
		Command: "/bin/sh",
		Args:    []string{"-c", "sleep 30"},
		Cols:    20,
		Rows:    5,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if err := cleanup(); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	// Done must be closed promptly after cleanup.
	select {
	case <-v.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("process did not exit after cleanup")
	}
	// Second cleanup is a safe no-op.
	if err := cleanup(); err != nil {
		t.Fatalf("second cleanup: %v", err)
	}
}

func TestSnapshotJSONRoundTrip(t *testing.T) {
	// Pure data-model test (no PTY needed): the web example serializes
	// snapshots as JSON, so the shape must be stable and round-trippable.
	s := termview.Snapshot{
		Cols:   2,
		Cursor: termview.Cursor{X: 1, Y: 0, Visible: true},
		Rows: []termview.Row{
			{Cells: []termview.Cell{
				{Rune: 'h', FG: 7, BG: 0, Bold: true},
				{Rune: 'i', FG: 2, BG: 1, Underline: true, Reverse: true},
			}},
		},
		Scrollback: []termview.Row{
			{Cells: []termview.Cell{{Rune: 'x'}}},
		},
	}
	data, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got termview.Snapshot
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !reflect.DeepEqual(s, got) {
		t.Fatalf("round trip mismatch:\nwant %+v\ngot  %+v", s, got)
	}
}
