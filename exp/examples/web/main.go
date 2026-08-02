// Command web is an EXPERIMENTAL example that renders a live termview in a web
// browser. It runs a child command under a PTY and streams JSON snapshots of
// the emulated screen to the browser over Server-Sent Events (SSE), where a
// little inline JavaScript paints them into a grid. Keystrokes typed in the
// page are POSTed back and forwarded to the child, so the view is interactive.
//
// Usage:
//
//	go run ./exp/examples/web -- <command> [args...]
//
// Examples:
//
//	go run ./exp/examples/web -- top
//	go run ./exp/examples/web -- /bin/sh
//
// Then open http://localhost:8080 in a browser. Use -addr to change the
// listen address.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"

	"github.com/grafana/a3/exp/termview"
)

func main() {
	addr := flag.String("addr", ":8080", "HTTP listen address")
	cols := flag.Int("cols", 100, "terminal columns")
	rows := flag.Int("rows", 30, "terminal rows")
	flag.Parse()

	command, args := parseArgs(flag.Args())

	view, cleanup, err := termview.New(context.Background(), termview.Config{
		Command: command,
		Args:    args,
		Cols:    *cols,
		Rows:    *rows,
	})
	if err != nil {
		log.Fatalf("termview: %v", err)
	}
	defer cleanup()

	srv := &server{view: view}
	mux := http.NewServeMux()
	mux.HandleFunc("/", srv.index)
	mux.HandleFunc("/stream", srv.stream)
	mux.HandleFunc("/input", srv.input)

	log.Printf("termview web example on http://localhost%s (command: %s)", *addr, command)
	log.Fatal(http.ListenAndServe(*addr, mux))
}

func parseArgs(argv []string) (string, []string) {
	if len(argv) == 0 {
		return "/bin/sh", nil
	}
	return argv[0], argv[1:]
}

type server struct {
	view *termview.View
}

func (s *server) index(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if _, err := io.WriteString(w, indexHTML); err != nil {
		log.Printf("write index response: %v", err)
	}
}

// stream pushes a JSON snapshot to the browser on every change via SSE.
func (s *server) stream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	frames, unsub := s.view.Subscribe()
	defer unsub()

	send := func(snap termview.Snapshot) error {
		data, err := json.Marshal(snap)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
			return err
		}
		flusher.Flush()
		return nil
	}

	// Send the current state immediately so a fresh client paints at once.
	if err := send(s.view.Snapshot()); err != nil {
		return
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case snap, ok := <-frames:
			if !ok {
				return
			}
			if err := send(snap); err != nil {
				return
			}
		}
	}
}

// input forwards keystrokes from the browser to the child process.
func (s *server) input(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 4096))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if _, err := s.view.Write(body); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

const indexHTML = `<!doctype html>
<html>
<head>
<meta charset="utf-8">
<title>termview (experimental)</title>
<style>
  body { background:#111; color:#ddd; font-family:sans-serif; margin:0; padding:1rem; }
  h1 { font-size:1rem; font-weight:600; }
  .hint { color:#888; font-size:.8rem; }
  #screen, #scrollback {
    font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
    font-size: 14px; line-height: 1.2; white-space: pre; outline: none;
    background:#000; padding:.5rem; border-radius:4px; display:inline-block;
  }
  #scrollback { color:#777; max-height:30vh; overflow:auto; }
</style>
</head>
<body>
  <h1>termview <span class="hint">(experimental live terminal view)</span></h1>
  <p class="hint">Click the screen and type to send input. Scrollback is above the live screen.</p>
  <div id="scrollback"></div>
  <div id="screen" tabindex="0"></div>
<script>
const screen = document.getElementById('screen');
const scrollback = document.getElementById('scrollback');

function paintRows(rows) {
  let html = '';
  for (const row of rows) {
    for (const cell of row.cells) {
      const ch = cell.rune ? String.fromCodePoint(cell.rune) : ' ';
      let style = '';
      if (cell.bold) style += 'font-weight:bold;';
      if (cell.underline) style += 'text-decoration:underline;';
      if (cell.italic) style += 'font-style:italic;';
      let fg = cell.fg, bg = cell.bg;
      if (cell.reverse) { const t = fg; fg = bg || 7; bg = t || 0; }
      if (fg) style += 'color:' + palette(fg) + ';';
      if (bg) style += 'background:' + palette(bg) + ';';
      html += '<span style="' + style + '">' + escapeHtml(ch) + '</span>';
    }
    html += '\n';
  }
  return html;
}

function palette(i) {
  // Minimal 16-color ANSI palette; higher indices fall back to a gray ramp.
  const base = ['#000','#c00','#0c0','#cc0','#00c','#c0c','#0cc','#ccc',
                '#666','#f66','#6f6','#ff6','#66f','#f6f','#6ff','#fff'];
  if (i < 16) return base[i];
  return '#' + ((i*1234567)&0xffffff).toString(16).padStart(6,'0');
}

function escapeHtml(s) {
  return s.replace(/&/g,'&amp;').replace(/</g,'&lt;').replace(/>/g,'&gt;');
}

const es = new EventSource('/stream');
es.onmessage = (e) => {
  const snap = JSON.parse(e.data);
  screen.innerHTML = paintRows(snap.rows);
  scrollback.innerHTML = paintRows(snap.scrollback || []);
  scrollback.scrollTop = scrollback.scrollHeight;
};

function send(bytes) {
  fetch('/input', { method:'POST', body: bytes });
}

screen.addEventListener('keydown', (e) => {
  let b = null;
  switch (e.key) {
    case 'Enter': b = '\r'; break;
    case 'Backspace': b = '\x7f'; break;
    case 'Tab': b = '\t'; break;
    case 'Escape': b = '\x1b'; break;
    case 'ArrowUp': b = '\x1b[A'; break;
    case 'ArrowDown': b = '\x1b[B'; break;
    case 'ArrowRight': b = '\x1b[C'; break;
    case 'ArrowLeft': b = '\x1b[D'; break;
    default:
      if (e.ctrlKey && e.key.length === 1) {
        b = String.fromCharCode(e.key.toUpperCase().charCodeAt(0) & 0x1f);
      } else if (e.key.length === 1) {
        b = e.key;
      }
  }
  if (b !== null) { e.preventDefault(); send(b); }
});
</script>
</body>
</html>`
