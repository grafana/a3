package a3

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/grafana/a3/internal/providers"
)

const defaultStreamID = "agent"

// storedTextEvent keeps a text update in the replay journal without retaining
// an O(N^2) copy of every growing prefix. Stream reconstructs Text from the
// thread's single buffer at endOffset; StreamDeltas skips prefix copies for
// callers that only consume Delta.
type storedTextEvent struct {
	id        string
	threadID  ThreadID
	delta     string
	endOffset int
}

func (storedTextEvent) streamEvent() {}

// Stream returns ordered provider-neutral lifecycle, text, activity, and
// interaction events.
//
// The stream replays events that happened before the caller subscribed, emits
// new events until the process finishes, and then closes. Canceling ctx stops this
// subscriber only; it does not stop the process.
func (r *Conversation) Stream(ctx context.Context) <-chan StreamEvent {
	return r.stream(ctx, true)
}

// StreamDeltas behaves like Stream but omits the cumulative TextEvent.Text
// prefix on delivered text events so streaming consumers that only read Delta
// avoid O(N^2) string copies across long replies.
func (r *Conversation) StreamDeltas(ctx context.Context) <-chan StreamEvent {
	return r.stream(ctx, false)
}

func (r *Conversation) stream(ctx context.Context, includeText bool) <-chan StreamEvent {
	if ctx == nil {
		ctx = context.Background()
	}
	r.claimInteractionStream()
	r.streamMu.Lock()
	r.streamReaders++
	r.streamMu.Unlock()
	out := make(chan StreamEvent)
	go func() {
		defer func() {
			r.streamMu.Lock()
			r.streamReaders--
			r.streamMu.Unlock()
			close(out)
		}()
		next := 0
		for {
			r.streamMu.Lock()
			if next < r.streamEventBase {
				gap := ReplayGapEvent{DroppedEvents: r.streamEventBase - next}
				next = r.streamEventBase
				r.streamMu.Unlock()
				select {
				case out <- gap:
				case <-ctx.Done():
					return
				}
				continue
			}
			if next-r.streamEventBase < len(r.streamEvents) {
				event := r.materializeStreamEventLocked(r.streamEvents[next-r.streamEventBase], includeText)
				next++
				r.streamMu.Unlock()
				select {
				case out <- event:
					r.streamMu.Lock()
					if r.req.SingleConsumerStream && !includeText && r.streamReaders == 1 && next > r.streamEventBase {
						count := next - r.streamEventBase
						clear(r.streamEvents[:count])
						r.streamEvents = r.streamEvents[count:]
						r.streamEventBase = next
					}
					r.streamMu.Unlock()
				case <-ctx.Done():
					return
				}
				continue
			}
			if r.streamClosed {
				if r.req.SingleConsumerStream && !includeText && r.streamReaders == 1 {
					r.streamEvents = nil
					r.streamText = nil
					r.streamThreadText = nil
				}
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

func (r *Conversation) retainStreamHistoryLocked() {
	limit := r.req.EventHistoryLimit
	if limit <= 0 || len(r.streamEvents) <= limit {
		return
	}
	discarded := len(r.streamEvents) - limit
	clear(r.streamEvents[:discarded])
	r.streamEvents = r.streamEvents[discarded:]
	r.streamEventBase += discarded
}

func (r *Conversation) materializeStreamEventLocked(event StreamEvent, includeText bool) StreamEvent {
	if stored, ok := event.(storedTextEvent); ok {
		ev := TextEvent{ID: stored.id, ThreadID: stored.threadID, Delta: stored.delta}
		if includeText {
			if stored.threadID != "" {
				buf := r.streamThreadText[stored.threadID]
				end := min(stored.endOffset, len(buf))
				ev.Text = string(buf[:end])
			} else {
				end := min(stored.endOffset, len(r.streamText))
				ev.Text = string(r.streamText[:end])
			}
		}
		return ev
	}
	return cloneStreamEvent(event)
}

func cloneStreamEvent(event StreamEvent) StreamEvent {
	if goal, ok := event.(GoalEvent); ok {
		goal.Goal = cloneGoal(goal.Goal)
		return goal
	}
	if tree, ok := event.(SessionTreeEvent); ok {
		tree.Entries = append([]SessionEntry(nil), tree.Entries...)
		return tree
	}
	if activity, ok := event.(ActivityEvent); ok {
		activity.Steps = append([]TaskStep(nil), activity.Steps...)
		activity.MCP = cloneMCPCall(activity.MCP)
		if activity.ExitCode != nil {
			code := *activity.ExitCode
			activity.ExitCode = &code
		}
		return activity
	}
	if interaction, ok := event.(InteractionEvent); ok {
		return cloneInteractionEvent(interaction)
	}
	// each subscriber gets its own categories.
	if usage, ok := event.(ContextUsageEvent); ok {
		usage.Categories = append([]ContextCategory(nil), usage.Categories...)
		return usage
	}
	// each subscriber gets its own choices.
	if options, ok := event.(SessionOptionsEvent); ok {
		options.Models = cloneSessionChoices(options.Models)
		options.Modes = cloneSessionChoices(options.Modes)
		options.ThoughtLevels = cloneSessionChoices(options.ThoughtLevels)
		return options
	}
	// each subscriber gets its own widget lines.
	if widget, ok := event.(ExtensionWidgetEvent); ok {
		widget.Lines = append([]string(nil), widget.Lines...)
		return widget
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
	// Claude Code's task list.
	if r.claudeTasks != nil && parsed.Recognized {
		parsed = r.claudeTasks.Observe(parsed)
	}
	if r.claudeGoals != nil && parsed.Recognized {
		parsed = r.claudeGoals.Observe(ev.Data, parsed)
	}
	if parsed.GoalUpdate != nil {
		r.appendGoal(parsed.GoalUpdate.Goal)
	}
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
		if fragment.ThreadID != "" {
			r.appendThreadText(id, fragment, ThreadID(fragment.ThreadID))
			continue
		}
		if fragment.Complete {
			r.appendStreamText(id, fragment.Text, fragment.Summary)
			continue
		}
		r.appendStreamDelta(id, fragment.Delta)
	}
	for _, fragment := range parsed.Reasoning {
		r.appendReasoning(fragment.ID, fragment.Delta, ThreadID(fragment.ThreadID))
	}
	for _, activity := range parsed.Activities {
		event := ActivityEvent{
			ID: activity.ID, ThreadID: ThreadID(activity.ThreadID), Kind: ActivityKind(activity.Kind), Status: Status(activity.Status),
			Label: activity.Label, Detail: activity.Detail, Tool: activity.Tool, Diff: activity.Diff, MCP: activity.MCP,
			Background: activity.Background, Time: ev.Time,
		}
		if activity.KnownOnly || activity.StartedBy != "" {
			r.appendTaskActivity(event, activity.KnownOnly, activity.StartedBy)
			continue
		}
		r.appendActivityAtCurrentText(event)
	}
	// a record that ends a thread may also carry its last text, which comes first.
	for _, thread := range parsed.Threads {
		r.appendThreadWithOrigin(ThreadEvent{
			ID: ThreadID(thread.ID), ParentID: ThreadID(thread.ParentID), Status: Status(thread.Status),
			Title: thread.Title, Prompt: thread.Prompt, Progress: thread.Progress,
		}, thread.KnownOnly)
	}
}

// appendTaskActivity adds the activity of a provider task, such as a
// background shell command. A knownOnly update applies only to an activity
// that still runs, and work that startedBy names a call of takes the call's
// label, such as its command, as its detail.
func (r *Conversation) appendTaskActivity(event ActivityEvent, knownOnly bool, startedBy string) {
	r.deliverStreamOperation(func() string {
		r.streamMu.Lock()
		defer r.streamMu.Unlock()
		if _, running := r.streamActive[event.ID]; knownOnly && !running {
			return ""
		}
		if call, ok := r.streamActive[startedBy]; ok && startedBy != "" && event.Detail == "" {
			event.Detail = call.Label
		}
		event.TextOffset = r.streamRuneCount
		if event.ThreadID != "" {
			event.TextOffset = utf8.RuneCount(r.streamThreadText[event.ThreadID])
		}
		r.appendActivityLocked(event)
		return ""
	})
}

// appendThreadText adds a child thread's text fragment. A complete message
// that the thread's text already ends with, such as a final report that
// repeats the last message, adds nothing.
func (r *Conversation) appendThreadText(id string, fragment providers.TextFragment, threadID ThreadID) {
	if !fragment.Complete {
		r.appendStreamDeltaForThread(id, fragment.Delta, threadID)
		return
	}
	r.deliverStreamOperation(func() string {
		r.streamMu.Lock()
		defer r.streamMu.Unlock()
		known := r.streamThreadText[threadID]
		text := strings.TrimSpace(fragment.Text)
		if r.streamClosed || text == "" || bytes.HasSuffix(bytes.TrimSpace(known), []byte(text)) {
			return ""
		}
		if len(known) > 0 && known[len(known)-1] != '\n' {
			text = "\n\n" + text
		}
		r.appendThreadDeltaLocked(id, text, threadID)
		return ""
	})
}

// appendThreadDeltaLocked adds a child thread's text delta. The child's text
// is its own, so it stays out of the root reply and Result.Message; the
// event's Text holds the child's text so far.
func (r *Conversation) appendThreadDeltaLocked(id, delta string, threadID ThreadID) {
	if r.streamThreadText == nil {
		r.streamThreadText = make(map[ThreadID][]byte)
	}
	buf := append(r.streamThreadText[threadID], delta...)
	r.streamThreadText[threadID] = buf
	r.appendStreamLocked(storedTextEvent{id: id, threadID: threadID, delta: delta, endOffset: len(buf)})
}

func (r *Conversation) appendRootTextLocked(id string, threadID ThreadID, delta string) {
	r.streamText = append(r.streamText, delta...)
	r.streamRuneCount += utf8.RuneCountInString(delta)
	r.appendStreamLocked(storedTextEvent{id: id, threadID: threadID, delta: delta, endOffset: len(r.streamText)})
}

// appendReasoning delivers a thinking delta in stream order with the text.
func (r *Conversation) appendReasoning(id, delta string, threadID ThreadID) {
	if delta == "" {
		return
	}
	r.deliverStreamOperation(func() string {
		r.streamMu.Lock()
		defer r.streamMu.Unlock()
		r.appendStreamLocked(ReasoningEvent{ID: id, ThreadID: threadID, Delta: delta})
		return ""
	})
}

// appendTextEnd delivers the end of an assistant message in stream order
// with its text.
func (r *Conversation) appendTextEnd(id string, threadID ThreadID) {
	r.deliverStreamOperation(func() string {
		r.streamMu.Lock()
		defer r.streamMu.Unlock()
		r.appendStreamLocked(TextEndEvent{ID: id, ThreadID: threadID})
		return ""
	})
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

		if threadID != "" {
			r.appendThreadDeltaLocked(id, delta, threadID)
			return ""
		}
		r.startStreamSegmentLocked(id, threadID)
		r.appendRootTextLocked(id, threadID, delta)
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
		if summary && endsWithSummaryBytes(r.streamText, text) {
			r.streamTextID = id
			r.streamSegmentDone = true
			return ""
		}
		r.startStreamSegmentLocked(id, "")
		segment := r.streamText[r.streamSegmentStart:]
		if bytes.HasSuffix(segment, []byte(text)) {
			r.streamSegmentDone = true
			return ""
		}
		delta := text
		if len(segment) > 0 && len(text) >= len(segment) && bytes.Equal([]byte(text[:len(segment)]), segment) {
			delta = text[len(segment):]
		}
		if delta == "" {
			r.streamSegmentDone = true
			return ""
		}
		r.streamSegmentDone = true
		r.appendRootTextLocked(id, "", delta)
		return ""
	})
}

// endsWithSummary reports whether the streamed text already ends with a
// provider's terminal summary. Claude Code's result after a continued turn
// joins several streamed messages with other line breaks than the stream
// has, so the texts are compared with their whitespace collapsed.
func endsWithSummary(streamed, summary string) bool {
	return endsWithSummaryBytes([]byte(streamed), summary)
}

func endsWithSummaryBytes(streamed []byte, summary string) bool {
	if bytes.HasSuffix(streamed, []byte(summary)) {
		return true
	}
	normalized := strings.Join(strings.Fields(summary), " ")
	return normalized != "" && strings.HasSuffix(strings.Join(strings.Fields(string(streamed)), " "), normalized)
}

func (r *Conversation) startStreamSegmentLocked(id string, threadID ThreadID) {
	if r.streamNeedsSeparator(id, threadID) {
		r.appendStreamSeparatorLocked(id, threadID)
		r.streamSegmentStart = len(r.streamText)
	}
	r.streamTextID = id
	r.streamTextThreadID = threadID
	r.streamSegmentDone = false
}

func (r *Conversation) streamNeedsSeparator(id string, threadID ThreadID) bool {
	if len(r.streamText) == 0 {
		return false
	}
	if r.streamSegmentDone {
		return true
	}
	return r.streamTextID != "" && (id != r.streamTextID || threadID != r.streamTextThreadID)
}

func (r *Conversation) appendStreamSeparatorLocked(id string, threadID ThreadID) {
	if len(r.streamText) > 0 && r.streamText[len(r.streamText)-1] == '\n' {
		return
	}
	r.appendRootTextLocked(id, threadID, "\n")
}

// appendThread reports a child thread's update. With knownOnly, it drops the
// update of a thread it did not report before, and a running update of one
// that ended, such as a late progress record.
func (r *Conversation) appendThreadWithOrigin(event ThreadEvent, knownOnly bool) {
	if event.ID == "" {
		return
	}
	if event.Status != StatusRunning {
		event.Progress = ""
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
		previous, known := r.streamThreads[event.ID]
		if knownOnly && (!known || (previous.Status != StatusRunning && event.Status == StatusRunning)) {
			return ""
		}
		if known {
			if event.ParentID == "" {
				event.ParentID = previous.ParentID
			}
			if event.Title == "" {
				event.Title = previous.Title
			}
			if event.Prompt == "" {
				event.Prompt = previous.Prompt
			}
			if event.Progress == "" && event.Status == StatusRunning {
				event.Progress = previous.Progress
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
		event.Progress = ""
		r.streamThreads[id] = event
		r.appendStreamLocked(event)
	}
}

func (r *Conversation) appendStreamLocked(event StreamEvent) {
	if r.streamClosed {
		return
	}
	r.streamEvents = append(r.streamEvents, event)
	r.retainStreamHistoryLocked()
	notify := r.streamNotify
	r.streamNotify = make(chan struct{})
	close(notify)
}

func (r *Conversation) appendActivityAtCurrentText(event ActivityEvent) {
	r.deliverStreamOperation(func() string {
		r.streamMu.Lock()
		defer r.streamMu.Unlock()
		event.TextOffset = r.streamRuneCount
		if event.ThreadID != "" {
			event.TextOffset = utf8.RuneCount(r.streamThreadText[event.ThreadID])
		}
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
	if event.Kind == ActivityKindTasks && len(event.Steps) == 0 {
		var steps []providers.TaskStep
		if err := json.Unmarshal([]byte(event.Detail), &steps); err == nil {
			event.Steps = taskSteps(steps)
			event.Detail = ""
		}
	}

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
			if event.Tool == "" {
				event.Tool = previous.Tool
			}
			if event.MCP == nil {
				event.MCP = previous.MCP
			} else if previous.MCP != nil && event.MCP.Server == "" {
				call := *previous.MCP
				if len(event.MCP.Result) > 0 {
					call.Result = event.MCP.Result
				}
				event.MCP = &call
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
			event.Background = event.Background || previous.Background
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
			event.TextOffset = r.streamRuneCount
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
		r.retainStreamHistoryLocked()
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
	return string(r.streamText)
}

func (r *Conversation) appendThread(event ThreadEvent) { r.appendThreadWithOrigin(event, false) }

func cloneMCPCall(call *MCPCall) *MCPCall {
	if call == nil {
		return nil
	}
	c := *call
	c.Arguments = append([]byte(nil), call.Arguments...)
	c.Result = append([]byte(nil), call.Result...)
	return &c
}

func cloneSessionChoices(in []SessionChoice) []SessionChoice {
	if in == nil {
		return nil
	}
	out := append([]SessionChoice(nil), in...)
	for i := range out {
		out[i].Params = append([]SessionParam(nil), out[i].Params...)
		for j := range out[i].Params {
			out[i].Params[j].Values = cloneSessionChoices(out[i].Params[j].Values)
		}
	}
	return out
}
