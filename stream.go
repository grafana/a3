package a3

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

const defaultStreamID = "agent"

// Stream returns ordered provider-neutral lifecycle, text, activity, and
// interaction events.
//
// The stream replays events that happened before the caller subscribed, emits
// new events until the process finishes, and then closes. Canceling ctx stops this
// subscriber only; it does not stop the process.
func (r *Conversation) Stream(ctx context.Context) <-chan StreamEvent {
	return r.stream(ctx, true)
}

// StreamDeltas replays and follows the same events as Stream, leaving TextEvent.Text
// empty for consumers that accumulate Delta themselves.
func (r *Conversation) StreamDeltas(ctx context.Context) <-chan StreamEvent {
	return r.stream(ctx, false)
}

func (r *Conversation) stream(ctx context.Context, includeText bool) <-chan StreamEvent {
	if ctx == nil {
		ctx = context.Background()
	}
	r.claimInteractionStream()
	out := make(chan StreamEvent)
	go func() {
		defer close(out)
		next := 0
		for {
			r.streamMu.Lock()
			for next < len(r.streamEvents) {
				event := cloneStreamEvent(r.streamEvents[next])
				if text, ok := event.(TextEvent); ok && !includeText {
					text.Text = ""
					event = text
				}
				next++
				r.streamMu.Unlock()
				select {
				case out <- event:
				case <-ctx.Done():
					return
				}
				r.streamMu.Lock()
			}
			if r.streamClosed {
				r.streamMu.Unlock()
				return
			}
			notify := r.streamNotify
			r.streamMu.Unlock()

			select {
			case <-notify:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out
}

func cloneStreamEvent(event StreamEvent) StreamEvent {
	if activity, ok := event.(ActivityEvent); ok && activity.MCP != nil {
		call := *activity.MCP
		activity.MCP = &call
		return activity
	}
	if interaction, ok := event.(InteractionEvent); ok {
		return cloneInteractionEvent(interaction)
	}
	return event
}

// IsRootThread reports whether id identifies the conversation's root thread.
// An empty ThreadID identifies the root thread.
func (r *Conversation) IsRootThread(id ThreadID) bool {
	return id == ""
}

func (r *Conversation) appendStreamFromEvent(ev Event) {
	if ev.Type != EventStdout {
		return
	}
	parsed := parseProviderStreamEvent(r.req.Provider, ev.Data)
	if parsed.Continuation != "" {
		r.captureContinuation(parsed.Continuation)
	}
	if parsed.Err != nil {
		r.setProtocolError(parsed.Err)
		return
	}
	if !parsed.Recognized {
		r.appendStreamDelta("stdout", ev.Data+"\n")
		return
	}
	for _, fragment := range parsed.Text {
		id := fragment.ID
		if id == "" {
			id = defaultStreamID
		}
		if fragment.Complete {
			r.appendStreamText(id, fragment.Text, fragment.Summary)
			continue
		}
		r.appendStreamDelta(id, fragment.Delta)
	}
	for _, activity := range parsed.Activities {
		r.appendActivityAtCurrentText(ActivityEvent{
			ID: activity.ID, Kind: ActivityKind(activity.Kind), Status: Status(activity.Status),
			Label: activity.Label, Detail: activity.Detail, MCP: activity.MCP, Time: ev.Time,
		})
	}
}

func (r *Conversation) appendStreamDelta(id, delta string) {
	r.appendStreamDeltaForThread(id, delta, "")
}

func (r *Conversation) appendStreamDeltaForThread(id, delta string, threadID ThreadID) {
	if delta == "" {
		return
	}
	r.deliverStreamOperation(func() string {
		r.streamMu.Lock()
		defer r.streamMu.Unlock()
		if r.streamClosed {
			return ""
		}
		r.startStreamSegmentLocked(id, threadID)
		r.streamText.WriteString(delta)
		r.appendStreamLocked(TextEvent{ID: id, ThreadID: threadID, Text: r.streamText.String(), Delta: delta})
		return ""
	})
}

func (r *Conversation) appendStreamText(id, text string, summary bool) {
	if text == "" {
		return
	}
	r.deliverStreamOperation(func() string {
		r.streamMu.Lock()
		defer r.streamMu.Unlock()
		if r.streamClosed {
			return ""
		}
		if summary && endsWithSummary(r.streamText.String(), text) {
			r.streamTextID = id
			r.streamSegmentDone = true
			return ""
		}
		r.startStreamSegmentLocked(id, "")
		segment := r.streamText.String()[r.streamSegmentStart:]
		if strings.HasSuffix(segment, text) {
			r.streamSegmentDone = true
			return ""
		}
		delta := text
		if strings.HasPrefix(text, segment) {
			delta = strings.TrimPrefix(text, segment)
		}
		if delta == "" {
			r.streamSegmentDone = true
			return ""
		}
		r.streamText.WriteString(delta)
		r.streamSegmentDone = true
		r.appendStreamLocked(TextEvent{ID: id, Text: r.streamText.String(), Delta: delta})
		return ""
	})
}

// A provider may join earlier messages with different whitespace in its final summary.
func endsWithSummary(streamed, summary string) bool {
	if strings.HasSuffix(streamed, summary) {
		return true
	}
	normalized := strings.Join(strings.Fields(summary), " ")
	return normalized != "" && strings.HasSuffix(strings.Join(strings.Fields(streamed), " "), normalized)
}

func (r *Conversation) startStreamSegmentLocked(id string, threadID ThreadID) {
	if r.streamNeedsSeparator(id, threadID) {
		r.appendStreamSeparatorLocked(id, threadID)
		r.streamSegmentStart = r.streamText.Len()
	}
	r.streamTextID = id
	r.streamTextThreadID = threadID
	r.streamSegmentDone = false
}

func (r *Conversation) streamNeedsSeparator(id string, threadID ThreadID) bool {
	if r.streamText.Len() == 0 {
		return false
	}
	if r.streamSegmentDone {
		return true
	}
	return r.streamTextID != "" && (id != r.streamTextID || threadID != r.streamTextThreadID)
}

func (r *Conversation) appendStreamSeparatorLocked(id string, threadID ThreadID) {
	if strings.HasSuffix(r.streamText.String(), "\n") {
		return
	}
	r.streamText.WriteByte('\n')
	r.appendStreamLocked(TextEvent{ID: id, ThreadID: threadID, Text: r.streamText.String(), Delta: "\n"})
}

func (r *Conversation) appendThread(event ThreadEvent) {
	if event.ID == "" {
		return
	}
	r.deliverStreamOperation(func() string {
		r.streamMu.Lock()
		defer r.streamMu.Unlock()
		if r.streamClosed {
			return ""
		}
		if r.streamThreads == nil {
			r.streamThreads = make(map[ThreadID]ThreadEvent)
		}
		if previous, ok := r.streamThreads[event.ID]; ok {
			if event.ParentID == "" {
				event.ParentID = previous.ParentID
			}
			if event == previous {
				return ""
			}
		}
		r.streamThreads[event.ID] = event
		r.appendStreamLocked(event)
		return ""
	})
}

func (r *Conversation) settleThreads(status Status) {
	r.deliverStreamOperation(func() string {
		r.streamMu.Lock()
		defer r.streamMu.Unlock()
		r.settleThreadsLocked(status)
		return ""
	})
}

func (r *Conversation) settleThreadsLocked(status Status) {
	ids := make([]string, 0, len(r.streamThreads))
	for id, event := range r.streamThreads {
		if event.Status == StatusRunning {
			ids = append(ids, string(id))
		}
	}
	sort.Strings(ids)
	for _, value := range ids {
		id := ThreadID(value)
		event := r.streamThreads[id]
		event.Status = status
		r.streamThreads[id] = event
		r.appendStreamLocked(event)
	}
}

func (r *Conversation) appendStreamLocked(event StreamEvent) {
	if r.streamClosed {
		return
	}
	r.streamEvents = append(r.streamEvents, event)
	notify := r.streamNotify
	r.streamNotify = make(chan struct{})
	close(notify)
}

func (r *Conversation) appendActivityAtCurrentText(event ActivityEvent) {
	r.deliverStreamOperation(func() string {
		r.streamMu.Lock()
		defer r.streamMu.Unlock()
		event.TextOffset = utf8.RuneCountInString(r.streamText.String())
		r.appendActivityLocked(event)
		return ""
	})
}

func (r *Conversation) appendActivity(event ActivityEvent) {
	r.deliverStreamOperation(func() string {
		r.streamMu.Lock()
		defer r.streamMu.Unlock()
		r.appendActivityLocked(event)
		return ""
	})
}

func (r *Conversation) appendActivityLocked(event ActivityEvent) {
	if r.streamClosed {
		return
	}
	if r.streamActive == nil {
		r.streamActive = make(map[string]ActivityEvent)
	}
	if event.Status == StatusRunning {
		r.streamActive[event.ID] = event
	} else {
		if previous, ok := r.streamActive[event.ID]; ok {
			if event.MCP == nil {
				event.MCP = previous.MCP
			}
			if event.Kind == "" {
				event.Kind = previous.Kind
			}
			if event.Label == "" {
				event.Label = previous.Label
			}
			if event.Detail == "" {
				event.Detail = previous.Detail
			}
		}
		delete(r.streamActive, event.ID)
	}
	r.appendStreamLocked(event)
}

func (r *Conversation) settleActivities(status Status, at time.Time) {
	r.deliverStreamOperation(func() string {
		r.streamMu.Lock()
		defer r.streamMu.Unlock()
		if r.streamClosed {
			return ""
		}
		ids := make([]string, 0, len(r.streamActive))
		for id := range r.streamActive {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			event := r.streamActive[id]
			event.Status = status
			event.TextOffset = utf8.RuneCountInString(r.streamText.String())
			event.Time = at
			delete(r.streamActive, id)
			r.appendStreamLocked(event)
		}
		return ""
	})
}

func (r *Conversation) appendProcessEvent(state ConversationState, exitCode int, at time.Time) {
	event := r.processEvent(state, exitCode, at)
	r.deliverStreamOperation(func() string {
		r.streamMu.Lock()
		defer r.streamMu.Unlock()
		r.appendStreamLocked(event)
		return ""
	})
}

func (r *Conversation) finishProcessStream(waitErr error, exitCode int, at time.Time) {
	event := r.processEvent(processStateForError(waitErr), exitCode, at)
	r.deliverStreamOperation(func() string {
		r.streamMu.Lock()
		defer r.streamMu.Unlock()
		if r.streamClosed {
			return ""
		}
		r.settleThreadsLocked(threadStatusForError(waitErr))
		r.streamEvents = append(r.streamEvents, event)
		r.streamClosed = true
		notify := r.streamNotify
		r.streamNotify = make(chan struct{})
		close(notify)
		return ""
	})
}

func threadStatusForError(err error) Status {
	if errors.Is(err, ErrStopped) {
		return StatusStopped
	}
	if err != nil {
		return StatusFailed
	}
	return StatusCompleted
}

func (r *Conversation) processEvent(state ConversationState, exitCode int, at time.Time) ConversationEvent {
	r.mu.Lock()
	subprocess := r.proc
	r.mu.Unlock()
	pid := 0
	pgid := 0
	if subprocess != nil {
		pid = subprocess.PID()
		pgid = subprocess.PGID()
	}
	return ConversationEvent{
		ID:           r.id,
		Provider:     r.req.Provider,
		Capabilities: r.capabilities,
		State:        state,
		PID:          pid,
		PGID:         pgid,
		ExitCode:     exitCode,
		Time:         at,
	}
}

func processStateForError(err error) ConversationState {
	if errors.Is(err, ErrStopped) {
		return ConversationStateStopped
	}
	if err != nil {
		return ConversationStateFailed
	}
	return ConversationStateCompleted
}

func (r *Conversation) closeStream() {
	r.streamMu.Lock()
	defer r.streamMu.Unlock()
	if r.streamClosed {
		return
	}
	r.streamClosed = true
	notify := r.streamNotify
	r.streamNotify = make(chan struct{})
	close(notify)
}

func (r *Conversation) streamMessage() string {
	r.streamMu.Lock()
	defer r.streamMu.Unlock()
	return r.streamText.String()
}
