package termview

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"

	"github.com/creack/pty"
	"github.com/hinshun/vt10x"
)

// vt10x stores display attributes as a bitmask in Glyph.Mode. The library does
// not export the bit positions, but it is frozen and the layout is stable. We
// mirror it here so we can decode attributes for our Cell model.
const (
	attrReverse   = 1 << 0
	attrUnderline = 1 << 1
	attrBold      = 1 << 2
	// bit 3 is the graphics charset flag, which vt10x has already applied to
	// the rune by the time we read it, so we ignore it.
	attrItalic = 1 << 4
)

// Config describes the child process and the initial terminal geometry.
type Config struct {
	// Command is the program to run, e.g. "/bin/sh" or "top". Required.
	Command string
	// Args are the arguments passed to Command.
	Args []string
	// Dir is the working directory for the child (optional).
	Dir string
	// Env is the environment for the child. When nil, the current process
	// environment is used. TERM is forced to "xterm-256color" if absent so
	// TUIs render in color.
	Env []string
	// Cols and Rows are the initial terminal size. Defaults to 80x24.
	Cols, Rows int
	// Scrollback is the maximum number of lines to retain that have scrolled
	// off the top of the screen. Defaults to 1000. Set to 0 to disable.
	Scrollback int
}

// View is a live, interactive view of a child process running under a PTY.
// It is safe for concurrent use. Observe it with Snapshot or Subscribe, drive
// it with Write and Resize, and tear it down with the cleanup function from
// New (or Close).
type View struct {
	ptmx *os.File
	cmd  *exec.Cmd
	term vt10x.Terminal

	maxScroll int

	mu         sync.Mutex
	scrollback []Row
	prevTop    []Row // previous visible rows, for scroll detection
	subs       map[int]chan Snapshot
	nextSub    int
	closed     bool

	done      chan struct{}
	closeOnce sync.Once
	closeErr  error
}

// PTYAvailable reports whether a PTY can be opened on this platform. Tests use
// it to skip gracefully where PTYs are unavailable.
func PTYAvailable() bool {
	p, t, err := pty.Open()
	if err != nil {
		return false
	}
	_ = p.Close()
	_ = t.Close()
	return true
}

// New starts cfg.Command under a PTY and returns a live View plus a cleanup
// function. The cleanup function tears down the PTY and the child process; it
// is safe to call exactly once and is an idempotent no-op afterwards. Mirrors
// the repo's NewClient cleanup style.
func New(ctx context.Context, cfg Config) (*View, func() error, error) {
	if cfg.Command == "" {
		return nil, nil, fmt.Errorf("termview: Command is required")
	}
	if cfg.Cols <= 0 {
		cfg.Cols = 80
	}
	if cfg.Rows <= 0 {
		cfg.Rows = 24
	}
	if cfg.Scrollback == 0 {
		cfg.Scrollback = 1000
	}

	cmd := exec.CommandContext(ctx, cfg.Command, cfg.Args...)
	cmd.Dir = cfg.Dir
	cmd.Env = ensureTerm(cfg.Env)

	ws := &pty.Winsize{Rows: uint16(cfg.Rows), Cols: uint16(cfg.Cols)}
	ptmx, err := pty.StartWithSize(cmd, ws)
	if err != nil {
		return nil, nil, fmt.Errorf("termview: start pty: %w", err)
	}

	v := &View{
		ptmx:      ptmx,
		cmd:       cmd,
		term:      vt10x.New(vt10x.WithSize(cfg.Cols, cfg.Rows)),
		maxScroll: cfg.Scrollback,
		subs:      make(map[int]chan Snapshot),
		done:      make(chan struct{}),
	}

	go v.pump()
	go v.waitProcess()

	return v, v.Close, nil
}

func ensureTerm(env []string) []string {
	if env == nil {
		env = os.Environ()
	}
	for _, e := range env {
		if len(e) >= 5 && e[:5] == "TERM=" {
			return env
		}
	}
	return append(env, "TERM=xterm-256color")
}

// pump reads PTY output, feeds it to the emulator, and notifies subscribers on
// every change. It returns when the PTY closes (child exited or we closed it).
//
// We feed the emulator one line at a time (splitting on '\n') rather than
// draining the whole buffer at once, so we can observe each individual scroll
// and capture the lines that leave the top of the screen into scrollback.
func (v *View) pump() {
	buf := make([]byte, 4096)
	var pending []byte
	for {
		n, err := v.ptmx.Read(buf)
		if n > 0 {
			pending = append(pending, buf[:n]...)
			pending = v.consume(pending, false)
			v.broadcast()
		}
		if err != nil {
			// Flush any trailing bytes that had no terminating newline.
			if len(pending) > 0 {
				v.consume(pending, true)
				v.broadcast()
			}
			return
		}
	}
}

// consume writes data to the emulator, capturing scroll at each newline. A
// scroll-up is triggered by the newline at the bottom of the screen; capturing
// immediately after each '\n' (before any following content is written) lets
// captureScroll observe a clean one-line upward shift and move the departing
// top line into scrollback. It returns the unwritten remainder. When flush is
// true the whole buffer is written.
func (v *View) consume(data []byte, flush bool) []byte {
	end := len(data)
	if !flush {
		// Defer any trailing bytes after the last newline; a partial line may
		// still be receiving content.
		if i := bytes.LastIndexByte(data, '\n'); i >= 0 {
			end = i + 1
		} else {
			end = 0
		}
	}
	for i := 0; i < end; {
		j := bytes.IndexByte(data[i:end], '\n')
		if j < 0 {
			v.writeChunk(data[i:end])
			break
		}
		// Write the line content (excluding the newline), then the newline on
		// its own so the scroll it causes is captured in isolation.
		v.writeChunk(data[i : i+j])
		v.writeChunk(data[i+j : i+j+1])
		i += j + 1
	}
	return data[end:]
}

// writeChunk applies bytes to the emulator and captures any scroll they caused.
func (v *View) writeChunk(b []byte) {
	if len(b) == 0 {
		return
	}
	if _, err := v.term.Write(b); err != nil {
		return
	}
	v.captureScroll()
}

// waitProcess reaps the child and signals Done once the process exits.
func (v *View) waitProcess() {
	_ = v.cmd.Wait()
	close(v.done)
}

// captureScroll detects when the visible screen has scrolled up by one or more
// lines and moves the lines that left the top into scrollback. vt10x keeps
// only the visible window, so we reconstruct scrollback by comparing the
// previous visible rows against the current ones.
func (v *View) captureScroll() {
	if v.maxScroll <= 0 {
		return
	}
	cur := v.readVisibleRows()

	v.mu.Lock()
	defer v.mu.Unlock()

	prev := v.prevTop
	v.prevTop = cur
	if len(prev) == 0 || len(prev) != len(cur) {
		return
	}

	// Find the largest shift n (1..len) such that prev[n:] == cur[:len-n].
	// That means n lines scrolled off the top.
	for n := 1; n < len(prev); n++ {
		if rowsEqual(prev[n:], cur[:len(cur)-n]) {
			for i := 0; i < n; i++ {
				v.scrollback = append(v.scrollback, prev[i])
			}
			if len(v.scrollback) > v.maxScroll {
				v.scrollback = v.scrollback[len(v.scrollback)-v.maxScroll:]
			}
			return
		}
	}
}

func rowsEqual(a, b []Row) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if len(a[i].Cells) != len(b[i].Cells) {
			return false
		}
		for j := range a[i].Cells {
			if a[i].Cells[j] != b[i].Cells[j] {
				return false
			}
		}
	}
	return true
}

// readVisibleRows reads the current visible screen from the emulator under its
// lock and converts glyphs to our Cell model.
func (v *View) readVisibleRows() []Row {
	v.term.Lock()
	defer v.term.Unlock()

	cols, rows := v.term.Size()
	out := make([]Row, rows)
	for y := 0; y < rows; y++ {
		cells := make([]Cell, cols)
		for x := 0; x < cols; x++ {
			cells[x] = glyphToCell(v.term.Cell(x, y))
		}
		out[y] = Row{Cells: cells}
	}
	return out
}

func glyphToCell(g vt10x.Glyph) Cell {
	r := g.Char
	if r == 0 {
		r = ' '
	}
	return Cell{
		Rune:      r,
		FG:        int(g.FG),
		BG:        int(g.BG),
		Bold:      g.Mode&attrBold != 0,
		Underline: g.Mode&attrUnderline != 0,
		Reverse:   g.Mode&attrReverse != 0,
		Italic:    g.Mode&attrItalic != 0,
	}
}

// Snapshot returns the current screen plus cursor, size and scrollback as
// structured, serializable data. It is safe to call concurrently.
func (v *View) Snapshot() Snapshot {
	rows := v.readVisibleRows()

	v.term.Lock()
	cols, _ := v.term.Size()
	cur := v.term.Cursor()
	visible := v.term.CursorVisible()
	title := v.term.Title()
	v.term.Unlock()

	v.mu.Lock()
	sb := make([]Row, len(v.scrollback))
	copy(sb, v.scrollback)
	v.mu.Unlock()

	return Snapshot{
		Cols:       cols,
		Cursor:     Cursor{X: cur.X, Y: cur.Y, Visible: visible},
		Rows:       rows,
		Scrollback: sb,
		Title:      title,
	}
}

// Subscribe returns a channel that receives a fresh Snapshot whenever the
// screen changes, and an unsubscribe function to stop and release it. The
// channel has a small buffer and drops intermediate frames under load so a
// slow consumer never blocks the emulator; the latest state always wins.
func (v *View) Subscribe() (<-chan Snapshot, func()) {
	ch := make(chan Snapshot, 1)

	v.mu.Lock()
	if v.closed {
		v.mu.Unlock()
		close(ch)
		return ch, func() {}
	}
	id := v.nextSub
	v.nextSub++
	v.subs[id] = ch
	v.mu.Unlock()

	var once sync.Once
	unsub := func() {
		once.Do(func() {
			v.mu.Lock()
			if sub, ok := v.subs[id]; ok {
				delete(v.subs, id)
				close(sub)
			}
			v.mu.Unlock()
		})
	}
	return ch, unsub
}

// broadcast sends the current snapshot to every subscriber without blocking.
func (v *View) broadcast() {
	v.mu.Lock()
	if len(v.subs) == 0 || v.closed {
		v.mu.Unlock()
		return
	}
	v.mu.Unlock()

	snap := v.Snapshot()

	v.mu.Lock()
	for _, ch := range v.subs {
		// Coalesce: drop a stale pending frame, then deliver the latest.
		select {
		case <-ch:
		default:
		}
		select {
		case ch <- snap:
		default:
		}
	}
	v.mu.Unlock()
}

// Write forwards bytes (typically keystrokes) to the child process, making the
// view interactive. It satisfies io.Writer.
func (v *View) Write(p []byte) (int, error) {
	return v.ptmx.Write(p)
}

// Resize changes the terminal size, updating both the PTY and the emulator so
// the child re-renders for the new geometry.
func (v *View) Resize(cols, rows int) error {
	if cols <= 0 || rows <= 0 {
		return fmt.Errorf("termview: resize needs positive cols and rows")
	}
	ws := &pty.Winsize{Rows: uint16(rows), Cols: uint16(cols)}
	if err := pty.Setsize(v.ptmx, ws); err != nil {
		return fmt.Errorf("termview: pty resize: %w", err)
	}
	v.term.Resize(cols, rows)
	v.broadcast()
	return nil
}

// Done returns a channel closed when the child process has exited.
func (v *View) Done() <-chan struct{} { return v.done }

// Close tears down the PTY and terminates the child process. It is safe to
// call multiple times; only the first call has any effect.
func (v *View) Close() error {
	v.closeOnce.Do(func() {
		v.mu.Lock()
		v.closed = true
		for id, ch := range v.subs {
			delete(v.subs, id)
			close(ch)
		}
		v.mu.Unlock()

		// Closing the PTY ends pump and signals the child its terminal is
		// gone. Killing the process guarantees it exits even if it ignores
		// the hangup.
		if err := v.ptmx.Close(); err != nil {
			v.closeErr = err
		}
		if v.cmd.Process != nil {
			_ = v.cmd.Process.Kill()
		}
		<-v.done
	})
	return v.closeErr
}

var _ io.Writer = (*View)(nil)
