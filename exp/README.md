# Experimental packages and examples

> **Experimental.** Everything under `exp/` is a sketch. The API may change or
> be removed without notice.

This directory contains:

- `termview`, an interactive terminal view API with TUI and browser examples;
- `examples/ai-ui`, a complete browser chat for the public `pkg/a3/ai-ui`
  Vercel AI SDK adapter.

## termview

Most coding agents are terminal UIs (TUIs). `termview` lets you *observe* and
*drive* one as live, structured data: it runs a child process under a
pseudo-terminal (PTY), feeds the output through a VT/terminal emulator, and
exposes the emulated screen as a serializable model plus a live update stream.

With that data you can re-render the same terminal anywhere — inside another
terminal, or in a web browser — and interact with it (forward keystrokes,
resize, watch it update live), including a **scrollback** history of lines that
have scrolled off the top.

## Data model

A `Snapshot` is an immutable view of the terminal at one instant. It is safe to
serialize (the web example sends it as JSON) and to hand to a renderer.

```go
type Cell struct {
    Rune      rune
    FG, BG    int   // palette indices (0 = default)
    Bold      bool
    Underline bool
    Reverse   bool
    Italic    bool
}

type Row struct { Cells []Cell }

type Cursor struct { X, Y int; Visible bool }

type Snapshot struct {
    Cols       int
    Cursor     Cursor
    Rows       []Row   // visible screen, top to bottom
    Scrollback []Row   // lines that scrolled off the top, oldest first
    Title      string
}
```

## API

```go
// Start a child under a PTY. Returns the view and a cleanup function in the
// repo's NewClient style.
v, cleanup, err := termview.New(ctx, termview.Config{
    Command:    "/bin/sh",
    Args:       []string{"-c", "top"},
    Cols:       100,
    Rows:       30,
    Scrollback: 1000, // lines retained off-screen (default 1000)
})
defer cleanup()

s := v.Snapshot()              // current screen as structured data

frames, unsub := v.Subscribe() // <-chan Snapshot, fires on every change
defer unsub()                  // channel coalesces: latest frame wins, never blocks

_, _ = v.Write([]byte("q"))    // forward input (io.Writer) — interactive
_ = v.Resize(120, 40)          // resize PTY + emulator
<-v.Done()                     // closed when the child exits
_ = v.Close()                  // tear down PTY + process (idempotent)
```

`termview.PTYAvailable()` reports whether a PTY can be opened, so callers (and
tests) can degrade gracefully on platforms without PTYs.

## Dependencies & design

- **PTY:** [`github.com/creack/pty`](https://github.com/creack/pty) — the
  de-facto modern Go PTY library; TUIs render exactly as in a real terminal.
- **VT emulator:** [`github.com/hinshun/vt10x`](https://github.com/hinshun/vt10x)
  — small, battle-tested screen model (grid of glyphs, cursor, resize). We do
  not hand-roll an ANSI parser.
- **TUI example:** [Bubble Tea](https://github.com/charmbracelet/bubbletea) +
  [Lip Gloss](https://github.com/charmbracelet/lipgloss).

`vt10x` keeps only the visible window — it does not retain scrolled-off lines.
Since the issue explicitly wants scroll to work, `termview` reconstructs
scrollback in its own layer: it feeds the emulator one line at a time and, when
the visible rows shift up by one, captures the departing top line into a
bounded scrollback ring.

## Examples

The terminal examples default to a simple command and accept your own after
`--`. The chat example selects an A3 provider with flags.

### AI SDK chat (`exp/examples/ai-ui`)

A complete browser chat using `@ai-sdk/react` and `DefaultChatTransport`
directly against the Go `pkg/a3/ai-ui` `NewHandler` helper. The page requires
no frontend build step.

```sh
go run ./exp/examples/ai-ui -provider codex -workdir .
# then open http://localhost:8080
```

### Terminal TUI (`exp/examples/tui`)

Renders the live view inside your terminal with Bubble Tea, forwarding keys and
resizing the child to the host terminal.

```sh
go run ./exp/examples/tui            # runs $SHELL (or /bin/sh)
go run ./exp/examples/tui -- top
go run ./exp/examples/tui -- vim
```

Press `ctrl+\` to quit (the child is torn down cleanly).

### Web browser (`exp/examples/web`)

A tiny stdlib `net/http` server that streams JSON snapshots over Server-Sent
Events (SSE) to an inline HTML/JS page, which paints them into a grid. Keys
typed in the page are POSTed back and forwarded to the child.

```sh
go run ./exp/examples/web -- top
# then open http://localhost:8080
```

Flags: `-addr` (default `:8080`), `-cols`, `-rows`.

## Tests

`go test ./exp/termview/` covers (TDD, red→green):

- rendering known text at expected cell positions and size;
- **scrollback**: emitting more lines than the screen height and asserting the
  earliest lines land in `Snapshot.Scrollback`;
- resize changing the reported size;
- input forwarding (write to the PTY shows up on screen);
- `Subscribe` delivering live updates;
- `Close` tearing down the process promptly and being a safe no-op when called
  twice;
- JSON round-trip of `Snapshot` (the shape the web example relies on).

PTY-backed tests skip gracefully via `PTYAvailable()` where PTYs are
unavailable; they run on Linux CI.
```
go test ./exp/...
```
