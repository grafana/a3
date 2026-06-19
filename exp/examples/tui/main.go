// Command tui is an EXPERIMENTAL example that renders a live termview inside
// another terminal using Bubble Tea. It runs a child command under a PTY and
// paints its emulated screen, updating live, forwarding keystrokes, and
// resizing the child to match the host terminal.
//
// Usage:
//
//	go run ./exp/examples/tui -- <command> [args...]
//
// Examples:
//
//	go run ./exp/examples/tui            # runs your $SHELL (or /bin/sh)
//	go run ./exp/examples/tui -- top
//	go run ./exp/examples/tui -- vim
//
// Press ctrl+\ to quit the viewer (the child is torn down cleanly).
package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/grafana/a3/exp/termview"
)

func main() {
	command, args := parseArgs(os.Args[1:])

	view, cleanup, err := termview.New(context.Background(), termview.Config{
		Command: command,
		Args:    args,
		Cols:    80,
		Rows:    24,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "termview: %v\n", err)
		os.Exit(1)
	}
	defer cleanup()

	p := tea.NewProgram(newModel(view))
	if _, err := p.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "tui: %v\n", err)
		os.Exit(1)
	}
}

// parseArgs returns the command to run. Everything after a "--" (or the first
// positional argument) is the command and its args. Defaults to the user's
// shell.
func parseArgs(argv []string) (string, []string) {
	for i, a := range argv {
		if a == "--" {
			argv = argv[i+1:]
			break
		}
	}
	if len(argv) == 0 {
		shell := os.Getenv("SHELL")
		if shell == "" {
			shell = "/bin/sh"
		}
		return shell, nil
	}
	return argv[0], argv[1:]
}

type frameMsg termview.Snapshot

type model struct {
	view   *termview.View
	snap   termview.Snapshot
	frames <-chan termview.Snapshot
	unsub  func()
}

func newModel(v *termview.View) model {
	frames, unsub := v.Subscribe()
	return model{view: v, snap: v.Snapshot(), frames: frames, unsub: unsub}
}

func (m model) Init() tea.Cmd {
	return m.waitForFrame
}

// waitForFrame blocks until the next snapshot arrives, then delivers it to the
// update loop and re-arms itself.
func (m model) waitForFrame() tea.Msg {
	s, ok := <-m.frames
	if !ok {
		return tea.Quit()
	}
	return frameMsg(s)
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case frameMsg:
		m.snap = termview.Snapshot(msg)
		return m, m.waitForFrame

	case tea.WindowSizeMsg:
		if err := m.view.Resize(msg.Width, msg.Height-1); err != nil {
			// Non-fatal: keep running at the old size.
			_ = err
		}
		return m, nil

	case tea.KeyPressMsg:
		key := msg.Key()
		if key.Mod == tea.ModCtrl && key.Code == '\\' {
			m.unsub()
			return m, tea.Quit
		}
		if b := keyToBytes(key); len(b) > 0 {
			if _, err := m.view.Write(b); err != nil {
				m.unsub()
				return m, tea.Quit
			}
		}
		return m, nil
	}
	return m, nil
}

func (m model) View() tea.View {
	var b strings.Builder
	for y := range m.snap.Rows {
		for _, c := range m.snap.Rows[y].Cells {
			b.WriteString(renderCell(c))
		}
		b.WriteByte('\n')
	}
	help := lipgloss.NewStyle().Faint(true).Render("ctrl+\\ to quit")
	b.WriteString(help)

	v := tea.NewView(b.String())
	v.AltScreen = true
	return v
}

// renderCell styles a single cell with lipgloss based on its attributes.
func renderCell(c termview.Cell) string {
	r := c.Rune
	if r == 0 {
		r = ' '
	}
	style := lipgloss.NewStyle().
		Bold(c.Bold).
		Underline(c.Underline).
		Italic(c.Italic).
		Reverse(c.Reverse)
	if c.FG > 0 {
		style = style.Foreground(lipgloss.Color(fmt.Sprint(c.FG)))
	}
	if c.BG > 0 {
		style = style.Background(lipgloss.Color(fmt.Sprint(c.BG)))
	}
	return style.Render(string(r))
}

// keyToBytes converts a Bubble Tea key into the byte sequence a terminal would
// send to the child, so input is forwarded faithfully.
func keyToBytes(k tea.Key) []byte {
	// Control combinations with a letter map to the C0 control byte, e.g.
	// ctrl+c -> 0x03, ctrl+d -> 0x04.
	if k.Mod == tea.ModCtrl && k.Code >= 'a' && k.Code <= 'z' {
		return []byte{byte(k.Code - 'a' + 1)}
	}

	switch k.Code {
	case tea.KeySpace:
		return []byte(" ")
	case tea.KeyEnter:
		return []byte("\r")
	case tea.KeyBackspace:
		return []byte{0x7f}
	case tea.KeyTab:
		return []byte("\t")
	case tea.KeyEsc:
		return []byte{0x1b}
	case tea.KeyUp:
		return []byte("\x1b[A")
	case tea.KeyDown:
		return []byte("\x1b[B")
	case tea.KeyRight:
		return []byte("\x1b[C")
	case tea.KeyLeft:
		return []byte("\x1b[D")
	}

	// Printable characters arrive as Text (e.g. "a", "A", "!").
	if k.Text != "" {
		return []byte(k.Text)
	}
	return nil
}
