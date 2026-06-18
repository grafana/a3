// Package termview is an EXPERIMENTAL, interactive "terminal view" API.
//
// Many coding agents are terminal UIs (TUIs). termview runs a child process
// attached to a pseudo-terminal (PTY), feeds its output through a VT/terminal
// emulator, and exposes the emulated screen as structured, serializable data
// plus a live subscription stream. With that data you can re-render the view
// anywhere: inside another terminal, or in a web browser. The view is also
// interactive: you can forward keystrokes to the child, resize it, and watch
// it update live, including a scrollback history of lines that have scrolled
// off the top of the screen.
//
// This package is experimental. Its API may change or be removed without
// notice. It deliberately keeps a small, idiomatic surface and lives entirely
// under exp/ so the maintainers can iterate freely.
package termview

// Cell is a single character cell on the emulated screen: a rune plus its
// foreground/background color and basic display attributes. Colors are the
// terminal's palette indices (0-255) or 0 for the default. The zero Cell is a
// blank space using default colors.
type Cell struct {
	Rune      rune `json:"rune"`
	FG        int  `json:"fg"`
	BG        int  `json:"bg"`
	Bold      bool `json:"bold,omitempty"`
	Underline bool `json:"underline,omitempty"`
	Reverse   bool `json:"reverse,omitempty"`
	Italic    bool `json:"italic,omitempty"`
}

// Row is a single line of cells.
type Row struct {
	Cells []Cell `json:"cells"`
}

// Cursor is the position and visibility of the text cursor.
type Cursor struct {
	X       int  `json:"x"`
	Y       int  `json:"y"`
	Visible bool `json:"visible"`
}

// Snapshot is an immutable view of the emulated terminal at a moment in time.
// It is safe to serialize (e.g. to JSON for the web example) and to hand to a
// renderer. Rows holds the visible screen, top to bottom; Scrollback holds
// lines that have scrolled off the top, oldest first.
type Snapshot struct {
	Cols       int    `json:"cols"`
	Cursor     Cursor `json:"cursor"`
	Rows       []Row  `json:"rows"`
	Scrollback []Row  `json:"scrollback"`
	Title      string `json:"title,omitempty"`
}

// RowsCount reports the number of visible rows (screen height).
func (s Snapshot) RowsCount() int { return len(s.Rows) }
