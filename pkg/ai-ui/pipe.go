package aiui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/grafana/a3"
)

type projectedChunk int

const (
	projectEvent projectedChunk = iota
	projectData
	projectFinish
	projectAbort
)

// Chunk is an opaque update for PipeStream. Construct chunks with Event,
// NamedData, Finish, or Abort.
type Chunk struct {
	kind   projectedChunk
	event  a3.StreamEvent
	data   Data
	result a3.Result
	err    error
	reason string
}

// Event projects one captured a3 stream event. Conversation, continuation,
// thread, activity, and interaction updates become persistent data parts. Text
// becomes an incremental assistant text part.
func Event(event a3.StreamEvent) Chunk {
	return Chunk{kind: projectEvent, event: event}
}

// NamedData projects one application-owned named data update. The activity,
// continuation, conversation, interaction and concrete a3.<name> library
// event names are reserved; other names, including other a3.* names, are allowed.
func NamedData(data Data) Chunk {
	return Chunk{kind: projectData, data: data}
}

// Finish settles a stream with the provider result and detailed server-side
// error. PipeStream sends only ChatOptions.PublicError to the browser.
func Finish(result a3.Result, err error) Chunk {
	return Chunk{kind: projectFinish, result: result, err: err}
}

// Abort ends a stream without presenting the cancellation as a provider error.
func Abort(reason string) Chunk {
	return Chunk{kind: projectAbort, reason: reason}
}

// PipeStream projects captured provider-neutral chunks into Vercel's UIMessage
// SSE protocol. It is intended for applications that persist or fan out a3
// events independently of an HTTP request. The source must end with a Finish or
// Abort chunk.
func PipeStream(ctx context.Context, w http.ResponseWriter, chunks <-chan Chunk, options ChatOptions) (a3.Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	projector, err := newProjector(w, options)
	if err != nil {
		return a3.Result{}, err
	}
	if chunks == nil {
		return projector.fail(errors.New("ai-ui: nil chunk stream"))
	}

	for {
		select {
		case <-ctx.Done():
			writeErr := projector.abort("request cancelled")
			return a3.Result{}, errors.Join(ErrAborted, ctx.Err(), writeErr)
		default:
		}
		select {
		case <-ctx.Done():
			writeErr := projector.abort("request cancelled")
			return a3.Result{}, errors.Join(ErrAborted, ctx.Err(), writeErr)
		case next, ok := <-chunks:
			if ctxErr := ctx.Err(); ctxErr != nil {
				writeErr := projector.abort("request cancelled")
				return a3.Result{}, errors.Join(ErrAborted, ctxErr, writeErr)
			}
			if !ok {
				return projector.fail(errors.New("ai-ui: chunk stream closed without a terminal chunk"))
			}
			terminal, result, projectErr := projector.project(next)
			if terminal {
				return result, projectErr
			}
			if projectErr != nil {
				return projector.fail(projectErr)
			}
		}
	}
}

type projector struct {
	writer       chunkWriter
	options      ChatOptions
	textID       string
	baseTextID   string
	textSequence int
	textStarted  bool
	terminal     bool
}

func newProjector(w http.ResponseWriter, options ChatOptions) (*projector, error) {
	if err := validateOptions(options); err != nil {
		return nil, err
	}
	writer, err := newSSEWriter(w)
	if err != nil {
		return nil, err
	}
	messageID := options.MessageID
	if messageID == "" {
		messageID = newMessageID()
	}
	textID := options.TextPartID
	if textID == "" {
		textID = messageID + "-text"
	}
	p := &projector{writer: writer, options: options, textID: textID, baseTextID: textID, textSequence: 1}
	if err := p.write(startChunk(messageID, options.MessageMetadata)); err != nil {
		return p, err
	}
	for _, data := range options.InitialData {
		dataChunk, err := newApplicationDataChunk(data)
		if err != nil {
			return p, err
		}
		if err := p.write(dataChunk); err != nil {
			return p, err
		}
	}
	if err := p.write(chunk{Type: chunkStartStep}); err != nil {
		return p, err
	}
	return p, nil
}

func (p *projector) project(next Chunk) (bool, a3.Result, error) {
	if p.terminal {
		return true, a3.Result{}, errors.New("ai-ui: chunk received after terminal chunk")
	}
	switch next.kind {
	case projectEvent:
		return false, a3.Result{}, p.writeEvent(next.event)
	case projectData:
		dataChunk, err := newApplicationDataChunk(next.data)
		if err != nil {
			return false, a3.Result{}, err
		}
		return false, a3.Result{}, p.write(dataChunk)
	case projectFinish:
		p.terminal = true
		return true, next.result, errors.Join(next.err, p.finish(next.err))
	case projectAbort:
		p.terminal = true
		return true, a3.Result{}, errors.Join(ErrAborted, p.abort(next.reason))
	default:
		return false, a3.Result{}, fmt.Errorf("ai-ui: unsupported projected chunk %d", next.kind)
	}
}

func (p *projector) writeEvent(event a3.StreamEvent) error {
	switch event := event.(type) {
	case a3.ConversationEvent:
		if event.ID == "" {
			return errors.New("ai-ui: conversation event has no ID")
		}
		conversation, err := newDataChunk(Data{
			Name: "conversation",
			ID:   event.ID,
			Value: conversationData{
				State:    event.State,
				Provider: event.Provider,
				Capabilities: conversationCapabilitiesData{
					Interrupt:              event.Capabilities.Interrupt,
					FollowUp:               event.Capabilities.FollowUp,
					Interactions:           event.Capabilities.Interactions,
					PermissionInteractions: event.Capabilities.PermissionInteractions,
				},
				PID:      event.PID,
				PGID:     event.PGID,
				ExitCode: event.ExitCode,
				Time:     event.Time,
			},
		})
		if err != nil {
			return err
		}
		return p.write(conversation)
	case a3.TextEvent:
		if event.ThreadID != "" || event.Delta == "" {
			return nil
		}
		if !p.textStarted {
			if err := p.write(chunk{Type: chunkTextStart, ID: p.textID}); err != nil {
				return err
			}
			p.textStarted = true
		}
		return p.write(chunk{Type: chunkTextDelta, ID: p.textID, Delta: event.Delta})
	case a3.TextEndEvent:
		if event.ThreadID != "" {
			return nil
		}
		return p.endText()
	case a3.ReasoningEvent:
		data, err := newDataChunk(Data{Name: "a3.reasoning", Value: event})
		if err != nil {
			return err
		}
		return p.write(data)
	case a3.ContextUsageEvent:
		data, err := newDataChunk(Data{Name: "a3.contextUsage", Value: event})
		if err != nil {
			return err
		}
		return p.write(data)
	case a3.CompactionEvent:
		data, err := newDataChunk(Data{Name: "a3.compaction", Value: event})
		if err != nil {
			return err
		}
		return p.write(data)
	case a3.NoticeEvent:
		data, err := newDataChunk(Data{Name: "a3.notice", Value: event})
		if err != nil {
			return err
		}
		return p.write(data)
	case a3.ExtensionStatusEvent:
		data, err := newDataChunk(Data{Name: "a3.extensionStatus", Value: event})
		if err != nil {
			return err
		}
		return p.write(data)
	case a3.ExtensionWidgetEvent:
		data, err := newDataChunk(Data{Name: "a3.extensionWidget", Value: event})
		if err != nil {
			return err
		}
		return p.write(data)
	case a3.EditorTextEvent:
		data, err := newDataChunk(Data{Name: "a3.editorText", Value: event})
		if err != nil {
			return err
		}
		return p.write(data)
	case a3.SessionOptionsEvent:
		data, err := newDataChunk(Data{Name: "a3.sessionOptions", Value: event})
		if err != nil {
			return err
		}
		return p.write(data)
	case a3.SessionTreeEvent:
		data, err := newDataChunk(Data{Name: "a3.sessionTree", Value: event})
		if err != nil {
			return err
		}
		return p.write(data)
	case a3.ReplayGapEvent:
		data, err := newDataChunk(Data{Name: "a3.replayGap", Value: event})
		if err != nil {
			return err
		}
		return p.write(data)
	case a3.GoalEvent:
		data, err := newDataChunk(Data{Name: "a3.goal", Value: event})
		if err != nil {
			return err
		}
		return p.write(data)
	case a3.SessionBusyEvent:
		data, err := newDataChunk(Data{Name: "a3.sessionBusy", Value: event})
		if err != nil {
			return err
		}
		return p.write(data)
	case a3.ContinuationEvent:
		continuation, err := newDataChunk(Data{
			Name:  "continuation",
			Value: continuationData{Continuation: event.Continuation},
		})
		if err != nil {
			return err
		}
		return p.write(continuation)
	case a3.ThreadEvent:
		thread, err := newDataChunk(Data{
			Name: "thread",
			ID:   string(event.ID),
			Value: threadData{
				ParentID: event.ParentID,
				Status:   event.Status,
			},
		})
		if err != nil {
			return err
		}
		return p.write(thread)
	case a3.ActivityEvent:
		if event.ID == "" {
			return errors.New("ai-ui: activity event has no ID")
		}
		activity, err := newDataChunk(Data{
			Name: "activity",
			ID:   event.ID,
			Value: activityData{
				Tool: event.Tool, ExitCode: event.ExitCode, Diff: event.Diff, MCP: event.MCP, Background: event.Background, Steps: event.Steps,
				ThreadID:   event.ThreadID,
				Kind:       event.Kind,
				Status:     event.Status,
				Label:      event.Label,
				Detail:     event.Detail,
				TextOffset: event.TextOffset,
				Time:       event.Time,
			},
		})
		if err != nil {
			return err
		}
		return p.write(activity)
	case a3.InteractionEvent:
		if event.ID == "" {
			return errors.New("ai-ui: interaction event has no ID")
		}
		var response *interactionResponseData
		secret := event.Secret
		for _, question := range event.Questions {
			secret = secret || question.Secret
		}
		if event.Response != nil && !secret {
			response = &interactionResponseData{
				ChoiceIDs: append([]string(nil), event.Response.ChoiceIDs...),
				Text:      event.Response.Text,
				Cancel:    event.Response.Cancel,
				Answers:   event.Response.Answers, Feedback: event.Response.Feedback,
			}
		}
		choices := make([]interactionChoiceData, len(event.Choices))
		for index, choice := range event.Choices {
			choices[index] = interactionChoiceData{
				ID: choice.ID, Label: choice.Label, Description: choice.Description,
				PermissionEffect: choice.PermissionEffect,
			}
		}
		if event.Choices == nil {
			choices = nil
		}
		interaction, err := newDataChunk(Data{
			Name: "interaction",
			ID:   event.ID,
			Value: interactionData{
				ThreadID: event.ThreadID, Kind: event.Kind, Status: event.Status,
				Title: event.Title, Prompt: event.Prompt, Choices: choices,
				AllowText: event.AllowText, Multiple: event.Multiple, Secret: event.Secret,
				Response: response, Questions: event.Questions, Plan: event.Plan, Feedback: event.Feedback,
			},
		})
		if err != nil {
			return err
		}
		return p.write(interaction)
	default:
		return fmt.Errorf("ai-ui: unsupported A3 stream event %T", event)
	}
}

type conversationData struct {
	State        a3.ConversationState         `json:"state"`
	Provider     a3.Provider                  `json:"provider"`
	Capabilities conversationCapabilitiesData `json:"capabilities"`
	PID          int                          `json:"pid"`
	PGID         int                          `json:"pgid"`
	ExitCode     int                          `json:"exitCode"`
	Time         time.Time                    `json:"time"`
}

type conversationCapabilitiesData struct {
	Interrupt              bool `json:"interrupt"`
	FollowUp               bool `json:"followUp"`
	Interactions           bool `json:"interactions"`
	PermissionInteractions bool `json:"permissionInteractions"`
}

type continuationData struct {
	Continuation a3.Continuation `json:"continuation"`
}

type threadData struct {
	ParentID a3.ThreadID `json:"parentId"`
	Status   a3.Status   `json:"status"`
}

type activityData struct {
	Tool       string          `json:"tool,omitempty"`
	ExitCode   *int            `json:"exitCode,omitempty"`
	Diff       string          `json:"diff,omitempty"`
	MCP        *a3.MCPCall     `json:"mcp,omitempty"`
	Background bool            `json:"background,omitempty"`
	Steps      []a3.TaskStep   `json:"steps,omitempty"`
	ThreadID   a3.ThreadID     `json:"threadId,omitempty"`
	Kind       a3.ActivityKind `json:"kind"`
	Status     a3.Status       `json:"status"`
	Label      string          `json:"label"`
	Detail     string          `json:"detail"`
	TextOffset int             `json:"textOffset"`
	Time       time.Time       `json:"time"`
}

type interactionData struct {
	Questions []a3.InteractionQuestion `json:"questions,omitempty"`
	Plan      string                   `json:"plan,omitempty"`
	Feedback  bool                     `json:"feedback,omitempty"`
	ThreadID  string                   `json:"threadId,omitempty"`
	Kind      a3.InteractionKind       `json:"kind"`
	Status    a3.Status                `json:"status"`
	Title     string                   `json:"title"`
	Prompt    string                   `json:"prompt"`
	Choices   []interactionChoiceData  `json:"choices"`
	AllowText bool                     `json:"allowText"`
	Multiple  bool                     `json:"multiple"`
	Secret    bool                     `json:"secret"`
	Response  *interactionResponseData `json:"response,omitempty"`
}

type interactionChoiceData struct {
	ID               string              `json:"id"`
	Label            string              `json:"label"`
	Description      string              `json:"description"`
	PermissionEffect a3.PermissionEffect `json:"permissionEffect,omitempty"`
}

type interactionResponseData struct {
	Answers   map[string]a3.QuestionAnswer `json:"answers,omitempty"`
	Feedback  string                       `json:"feedback,omitempty"`
	ChoiceIDs []string                     `json:"choiceIds,omitempty"`
	Text      string                       `json:"text,omitempty"`
	Cancel    bool                         `json:"cancel,omitempty"`
}

func (p *projector) finish(backendErr error) error {
	if errors.Is(backendErr, a3.ErrStopped) {
		return p.abort("conversation stopped")
	}
	if err := p.endText(); err != nil {
		return err
	}
	if err := p.write(chunk{Type: chunkFinishStep}); err != nil {
		return err
	}
	if backendErr != nil {
		if err := p.write(chunk{Type: chunkError, ErrorText: p.publicError()}); err != nil {
			return err
		}
		if err := p.write(finishChunk("error", p.options.FinishMetadata)); err != nil {
			return err
		}
		return p.writer.close()
	}
	if err := p.write(finishChunk("stop", p.options.FinishMetadata)); err != nil {
		return err
	}
	return p.writer.close()
}

func (p *projector) abort(reason string) error {
	if err := p.endText(); err != nil {
		return err
	}
	if err := p.write(chunk{Type: chunkFinishStep}); err != nil {
		return err
	}
	if err := p.write(chunk{Type: chunkAbort, Reason: reason}); err != nil {
		return err
	}
	return p.writer.close()
}

func (p *projector) fail(backendErr error) (a3.Result, error) {
	p.terminal = true
	writeErr := p.endText()
	if writeErr == nil {
		writeErr = p.write(chunk{Type: chunkFinishStep})
	}
	if writeErr == nil {
		writeErr = p.write(chunk{Type: chunkError, ErrorText: p.publicError()})
	}
	if writeErr == nil {
		writeErr = p.write(finishChunk("error", p.options.FinishMetadata))
	}
	return a3.Result{}, errors.Join(backendErr, writeErr, p.writer.close())
}

func (p *projector) endText() error {
	if !p.textStarted {
		return nil
	}
	if err := p.write(chunk{Type: chunkTextEnd, ID: p.textID}); err != nil {
		return err
	}
	p.textStarted = false
	p.textSequence++
	p.textID = fmt.Sprintf("%s-%d", p.baseTextID, p.textSequence)
	return nil
}

func (p *projector) publicError() string {
	if p.options.PublicError != "" {
		return p.options.PublicError
	}
	return defaultPublicError
}

func (p *projector) write(value chunk) error {
	return p.writer.writeChunk(value)
}

func newApplicationDataChunk(data Data) (chunk, error) {
	switch data.Name {
	case "activity", "continuation", "conversation", "interaction",
		"a3.reasoning", "a3.contextUsage", "a3.compaction", "a3.notice", "a3.extensionStatus", "a3.extensionWidget", "a3.editorText", "a3.sessionOptions", "a3.sessionTree", "a3.replayGap", "a3.sessionBusy", "a3.goal":
		return chunk{}, fmt.Errorf("ai-ui: data name %s is reserved for A3 stream events", data.Name)
	}
	dataChunk, err := newDataChunk(data)
	if err != nil {
		return chunk{}, err
	}
	if _, err := json.Marshal(dataChunk); err != nil {
		return chunk{}, fmt.Errorf("ai-ui: encode data %q: %w", data.Name, err)
	}
	return dataChunk, nil
}
