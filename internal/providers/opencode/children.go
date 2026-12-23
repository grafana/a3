package opencode

import (
	"encoding/json"
	"strings"

	"github.com/grafana/a3/internal/providers"
)

// Children reads the events of OpenCode's server (GET /event) and reports
// the child sessions of one root session, such as the session of a task
// subagent, as threads with their text and tool work. OpenCode's ACP agent
// reports only the sessions it opened, so a child's work does not reach ACP.
//
// A thread's ID is the child's session ID. A child of a child names its
// parent in ParentID. The prompt is the text of the child's first user
// message.
type Children struct {
	root string
	// parents maps each followed child session to its parent session.
	parents map[string]string
	// status is each child's last reported thread status.
	status map[string]string
	// prompted holds the children whose prompt was reported.
	prompted map[string]bool
	// roles maps a child's message IDs to their roles, from message.updated,
	// which OpenCode sends before the message's parts.
	roles map[string]string
	// parts maps a child's part IDs to their types, for text deltas, which
	// do not name the type.
	parts map[string]string
	// text is the text of each assistant text part reported so far.
	text map[string]string
}

// NewChildren follows the child sessions of the session root.
func NewChildren(root string) *Children {
	return &Children{
		root:     root,
		parents:  make(map[string]string),
		status:   make(map[string]string),
		prompted: make(map[string]bool),
		roles:    make(map[string]string),
		parts:    make(map[string]string),
		text:     make(map[string]string),
	}
}

type serverEvent struct {
	Type       string `json:"type"`
	Properties struct {
		Info struct {
			ID        string `json:"id"`
			SessionID string `json:"sessionID"`
			ParentID  string `json:"parentID"`
			Role      string `json:"role"`
			Title     string `json:"title"`
		} `json:"info"`
		SessionID string `json:"sessionID"`
		MessageID string `json:"messageID"`
		PartID    string `json:"partID"`
		Field     string `json:"field"`
		Delta     string `json:"delta"`
		Status    struct {
			Type string `json:"type"`
		} `json:"status"`
		Error *struct {
			Name string `json:"name"`
		} `json:"error"`
		Part serverPart `json:"part"`
	} `json:"properties"`
}

type serverPart struct {
	ID        string `json:"id"`
	SessionID string `json:"sessionID"`
	MessageID string `json:"messageID"`
	Type      string `json:"type"`
	Text      string `json:"text"`
	Synthetic bool   `json:"synthetic"`
	CallID    string `json:"callID"`
	Tool      string `json:"tool"`
	State     struct {
		Status string         `json:"status"`
		Input  map[string]any `json:"input"`
		Output string         `json:"output"`
		Error  string         `json:"error"`
	} `json:"state"`
}

// Observe reads one event of the server and returns what it tells about
// the children. Events of other sessions return nothing.
func (c *Children) Observe(data []byte) providers.StreamEvent {
	var event serverEvent
	if err := json.Unmarshal(data, &event); err != nil {
		return providers.StreamEvent{}
	}
	props := event.Properties
	switch event.Type {
	case "session.created", "session.updated":
		return c.session(props.Info.ID, props.Info.ParentID, props.Info.Title)
	case "message.updated":
		if c.followed(props.Info.SessionID) {
			c.roles[props.Info.ID] = props.Info.Role
		}
	case "message.part.updated":
		if c.followed(props.Part.SessionID) {
			return c.part(props.Part)
		}
	case "message.part.delta":
		if c.followed(props.SessionID) && props.Field == "text" && c.parts[props.PartID] == "text" &&
			c.roles[props.MessageID] == "assistant" {
			c.text[props.PartID] += props.Delta
			return c.childText(props.SessionID, props.PartID, props.Delta)
		}
	case "session.status":
		switch props.Status.Type {
		case "idle":
			return c.setStatus(props.SessionID, "completed")
		case "busy", "retry":
			// A later task call can prompt the same child again.
			return c.setStatus(props.SessionID, "running")
		}
	case "session.idle":
		return c.setStatus(props.SessionID, "completed")
	case "session.error":
		if props.Error != nil && props.Error.Name == "MessageAbortedError" {
			return c.setStatus(props.SessionID, "stopped")
		}
		return c.setStatus(props.SessionID, "failed")
	}
	return providers.StreamEvent{}
}

func (c *Children) followed(session string) bool {
	_, ok := c.parents[session]
	return ok
}

// session starts to follow a session whose parent is the root or a followed
// child, and reports a later title of a followed one.
func (c *Children) session(id, parent, title string) providers.StreamEvent {
	if id == "" || parent == "" || (parent != c.root && !c.followed(parent)) {
		return providers.StreamEvent{}
	}
	if !c.followed(id) {
		c.parents[id] = parent
		c.status[id] = "running"
	}
	return c.thread(providers.Thread{ID: id, Title: title})
}

func (c *Children) part(part serverPart) providers.StreamEvent {
	child := part.SessionID
	c.parts[part.ID] = part.Type
	switch part.Type {
	case "text":
		switch c.roles[part.MessageID] {
		case "user":
			if c.prompted[child] || part.Synthetic || strings.TrimSpace(part.Text) == "" {
				return providers.StreamEvent{}
			}
			c.prompted[child] = true
			return c.thread(providers.Thread{ID: child, Prompt: part.Text})
		case "assistant":
			// A part's text only grows; a final update repeats the deltas.
			seen := c.text[part.ID]
			delta, ok := strings.CutPrefix(part.Text, seen)
			if !ok || delta == "" {
				return providers.StreamEvent{}
			}
			c.text[part.ID] = part.Text
			return c.childText(child, part.ID, delta)
		}
	case "tool":
		// Model-made call IDs can repeat the parent's, so the child's ID
		// scopes them.
		activity := toolActivity("opencode:"+child+":"+part.CallID, part.Tool, part.State.Input, "running")
		activity.ThreadID = child
		switch part.State.Status {
		case "completed", "error":
			activity.Status = terminalStatus(part.State.Status)
			activity.Detail = boundedDetail(firstNonEmpty(part.State.Error, part.State.Output))
		}
		return providers.StreamEvent{Recognized: true, Activities: []providers.Activity{activity}}
	}
	return providers.StreamEvent{}
}

func (c *Children) childText(child, part, delta string) providers.StreamEvent {
	return providers.StreamEvent{Recognized: true, Text: []providers.TextFragment{{
		ID: "opencode:" + part, ThreadID: child, Delta: delta,
	}}}
}

// setStatus sets a followed child's status. OpenCode reports a status for every
// session, so a status the child already has reports nothing.
func (c *Children) setStatus(child, status string) providers.StreamEvent {
	if !c.followed(child) || c.status[child] == status {
		return providers.StreamEvent{}
	}
	c.status[child] = status
	return c.thread(providers.Thread{ID: child})
}

// thread reports a followed child with its current status and parent.
func (c *Children) thread(thread providers.Thread) providers.StreamEvent {
	thread.Status = c.status[thread.ID]
	if parent := c.parents[thread.ID]; parent != c.root {
		thread.ParentID = parent
	}
	return providers.StreamEvent{Recognized: true, Threads: []providers.Thread{thread}}
}
