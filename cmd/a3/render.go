package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/grafana/a3"
)

const (
	maxTextLen   = 2000
	maxResultLen = 120
	ellipsis     = "…"

	ansiReset  = "\x1b[0m"
	ansiDim    = "\x1b[2m"
	ansiYellow = "\x1b[33m"
	ansiRed    = "\x1b[31m"
)

// streamRenderer renders the provider-neutral process stream. Raw provider
// stdout bypasses normalization through Line when --raw is selected.
type streamRenderer struct {
	w     io.Writer
	raw   bool
	color bool

	lineOpen bool
	lastErr  error
	threadID a3.ThreadID
}

func newStreamRenderer(w io.Writer, raw, color bool) *streamRenderer {
	return &streamRenderer{w: w, raw: raw, color: color}
}

func (r *streamRenderer) Prompt(prompt string) {
	if r.raw {
		return
	}
	if prompt = collapse(prompt); prompt != "" {
		r.write(r.paint(ansiDim, "> ") + truncate(prompt, maxTextLen))
	}
}

// Line passes one raw provider stdout record through unchanged.
func (r *streamRenderer) Line(event a3.Event) {
	r.write(event.Data)
}

func (r *streamRenderer) Stream(event a3.StreamEvent) {
	if r.raw || r.lastErr != nil {
		return
	}
	switch event := event.(type) {
	case a3.ThreadEvent:
		r.endOpenLine()
		label := string(event.ID)
		if event.ParentID != "" {
			label += " (parent " + string(event.ParentID) + ")"
		}
		r.write(r.paint(activityStyle(event.Status), fmt.Sprintf("[thread %s] %s", event.Status, label)))
	case a3.TextEvent:
		if event.Delta == "" {
			return
		}
		r.showThread(event.ThreadID)
		if _, err := io.WriteString(r.w, event.Delta); err != nil {
			r.lastErr = err
			return
		}
		r.lineOpen = !strings.HasSuffix(event.Delta, "\n")
	case a3.ActivityEvent:
		r.endOpenLine()
		label := collapse(event.Label)
		if label == "" {
			label = string(event.Kind)
		}
		if detail := collapse(event.Detail); detail != "" {
			label += " (" + truncate(detail, maxResultLen) + ")"
		}
		if event.ThreadID != "" {
			label += " [thread " + string(event.ThreadID) + "]"
		}
		r.write(r.paint(activityStyle(event.Status), fmt.Sprintf("[%s %s] %s", event.Kind, event.Status, label)))
	case a3.InteractionEvent:
		r.interaction(event)
	}
}

func (r *streamRenderer) interaction(event a3.InteractionEvent) {
	r.endOpenLine()
	kind := string(event.Kind)
	if kind == "" {
		kind = "interaction"
	}
	title := collapse(event.Title)
	if title == "" {
		title = kind
	}
	r.write(r.paint(activityStyle(event.Status), fmt.Sprintf("[%s %s] %s", kind, event.Status, title)))
	if event.Status != a3.StatusRunning {
		return
	}
	if prompt := strings.TrimSpace(event.Prompt); prompt != "" && collapse(prompt) != title {
		r.write(prompt)
	}
	if event.Kind == a3.InteractionKindQuestion && len(event.Questions) > 0 {
		for _, question := range event.Questions {
			r.write(fmt.Sprintf("%s [%s]", question.Text, question.ID))
			for i, option := range question.Options {
				r.write(fmt.Sprintf("  %d) %s", i+1, option.Label))
			}
		}
		if len(event.Questions) == 1 {
			r.write("Reply with a choice number, answer text, or /cancel.")
		} else {
			r.write(`Reply with a JSON object keyed by question ID, using {"selected":["choice"]} or {"text":"answer"} for each answer. /cancel cancels.`)
		}
		return
	}

	for index, choice := range event.Choices {
		line := fmt.Sprintf("  %d) %s", index+1, collapse(choice.Label))
		if description := collapse(choice.Description); description != "" {
			line += " — " + description
		}
		line += " [" + choice.ID + "]"
		r.write(line)
	}
	switch {
	case len(event.Choices) > 0 && event.AllowText && event.Multiple:
		r.write("Reply with choice numbers or IDs separated by commas, free text, or /cancel.")
	case len(event.Choices) > 0 && event.AllowText:
		r.write("Reply with a choice number or ID, free text, or /cancel.")
	case len(event.Choices) > 0 && event.Multiple:
		r.write("Reply with choice numbers or IDs separated by commas; /cancel cancels.")
	case len(event.Choices) > 0:
		r.write("Reply with a choice number or ID; /cancel cancels.")
	case event.AllowText:
		r.write("Reply with text; /cancel cancels.")
	default:
		r.write("Reply with /cancel.")
	}
}

func (r *streamRenderer) showThread(id a3.ThreadID) {
	if id == r.threadID {
		return
	}
	r.endOpenLine()
	if id == "" {
		if r.threadID != "" {
			r.write(r.paint(ansiDim, "[thread root]"))
		}
	} else {
		r.write(r.paint(ansiDim, "[thread "+string(id)+"]"))
	}
	r.threadID = id
}

func (r *streamRenderer) Close() error {
	r.endOpenLine()
	return r.lastErr
}

func (r *streamRenderer) endOpenLine() {
	if !r.lineOpen || r.lastErr != nil {
		return
	}
	if _, err := io.WriteString(r.w, "\n"); err != nil {
		r.lastErr = err
		return
	}
	r.lineOpen = false
}

func (r *streamRenderer) write(line string) {
	if r.lastErr != nil {
		return
	}
	r.endOpenLine()
	_, r.lastErr = io.WriteString(r.w, line+"\n")
}

func (r *streamRenderer) paint(code, text string) string {
	if !r.color || text == "" {
		return text
	}
	return code + text + ansiReset
}

func activityStyle(status a3.Status) string {
	switch status {
	case a3.StatusFailed, a3.StatusStopped:
		return ansiRed
	case a3.StatusCompleted:
		return ansiDim
	default:
		return ansiYellow
	}
}

func collapse(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

func truncate(text string, max int) string {
	runes := []rune(text)
	if len(runes) <= max {
		return text
	}
	return string(runes[:max]) + ellipsis
}
