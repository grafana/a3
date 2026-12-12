package acp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"

	"github.com/grafana/a3/internal/providers"
)

// cursorAskQuestionMethod is the request Cursor's AskQuestion tool sends to
// the client. Its name has no leading "_", so the ACP SDK does not route it
// to an extension handler and the runtime answers it itself.
const cursorAskQuestionMethod = "cursor/ask_question"

// cursorQuestionTool is the _toolName of Cursor's AskQuestion tool call.
const cursorQuestionTool = "askQuestion"

// PendingQuestionTool is an agent's own question tool whose call stays
// pending, with the questions in its raw input, until the next prompt
// answers it, as Antigravity's ask_question does. The agent ends the prompt
// turn while the call waits.
type PendingQuestionTool struct {
	// Name is the tool's native name, reported as Activity.Tool.
	Name string
	// Title is the tool call's title, which identifies the tool.
	Title string
}

// questionPrompt is one question interaction waiting for the caller.
type questionPrompt struct {
	runtime   *Runtime
	key       string
	questions []providers.Question
	canceled  chan struct{}
	// respond sends the answer to the agent. It runs once, under mu.
	respond func(Response) error

	mu   sync.Mutex
	done bool
}

func (r *Runtime) newQuestionPrompt(key string, questions []providers.Question, respond func(Response) error) *questionPrompt {
	prompt := &questionPrompt{runtime: r, key: key, questions: questions, canceled: make(chan struct{}), respond: respond}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.settled {
		prompt.resolveExternally()
		return prompt
	}
	if r.questions == nil {
		r.questions = make(map[string]*questionPrompt)
	}
	r.questions[key] = prompt
	return prompt
}

func (p *questionPrompt) send(ctx context.Context, response Response) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if err := questionResponseError(p.questions, response); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.done {
		return ErrInteractionResponded
	}
	if err := p.respond(response); err != nil {
		return err
	}
	p.done = true
	p.runtime.forgetQuestion(p)
	return nil
}

// resolveExternally settles the prompt without a reply because the run ended.
func (p *questionPrompt) resolveExternally() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.done {
		return
	}
	p.done = true
	close(p.canceled)
}

func (r *Runtime) forgetQuestion(prompt *questionPrompt) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.questions[prompt.key] == prompt {
		delete(r.questions, prompt.key)
	}
}

func questionResponseError(questions []providers.Question, response Response) error {
	if response.Text != "" || len(response.ChoiceIDs) > 0 {
		return fmt.Errorf("%w: a question takes answers", ErrInvalidInteractionResponse)
	}
	if response.Cancel {
		if len(response.Answers) > 0 {
			return fmt.Errorf("%w: cancellation must not include answers", ErrInvalidInteractionResponse)
		}
		return nil
	}
	if reason := providers.QuestionAnswersInvalid(questions, response.Answers); reason != "" {
		return fmt.Errorf("%w: %s", ErrInvalidInteractionResponse, reason)
	}
	return nil
}

// questionToolName returns the native name of a question tool call, or ""
// for any other call. A call stays recognized for its later updates, which
// may omit the raw input.
func (r *Runtime) questionToolName(id, title string, rawInput any) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if name, ok := r.questionCalls[id]; ok {
		return name
	}
	name := ""
	if input, ok := rawInput.(map[string]any); ok && input["_toolName"] == cursorQuestionTool {
		name = cursorQuestionTool
	}
	if tool := r.config.PendingQuestionTool; tool != nil && title == tool.Title {
		name = tool.Name
	}
	if name == "" {
		return ""
	}
	if r.questionCalls == nil {
		r.questionCalls = make(map[string]string)
	}
	r.questionCalls[id] = name
	return name
}

// activityTool reports a question tool call by its native name, so the
// caller can tell it from the interaction that shows its questions. Other
// calls keep their ACP tool kind.
func (r *Runtime) activityTool(id string, call Activity, rawInput any) string {
	if name := r.questionToolName(id, call.Label, rawInput); name != "" {
		return name
	}
	return call.Tool
}

// followQuestionCall asks the questions of a PendingQuestionTool call.
func (r *Runtime) followQuestionCall(id, title string, rawInput any, status string) {
	tool := r.config.PendingQuestionTool
	if tool == nil || r.questionToolName(id, title, rawInput) != tool.Name {
		return
	}
	r.askPendingQuestions(id, status, rawInput)
}

// cursorQuestionRequest is the cursor/ask_question params.
type cursorQuestionRequest struct {
	ToolCallID string `json:"toolCallId"`
	Title      string `json:"title"`
	Questions  []struct {
		ID      string `json:"id"`
		Prompt  string `json:"prompt"`
		Options []struct {
			ID    string `json:"id"`
			Label string `json:"label"`
		} `json:"options"`
		AllowMultiple bool `json:"allowMultiple"`
	} `json:"questions"`
}

// askCursorQuestions publishes a cursor/ask_question request as a question
// interaction and answers the request when the caller does. Cursor takes no
// answer of the user's own, so the questions allow none. A cancel skips the
// questions; Cursor then continues without the answers.
func (r *Runtime) askCursorQuestions(id json.RawMessage, line string) {
	var message struct {
		Params cursorQuestionRequest `json:"params"`
	}
	if err := json.Unmarshal([]byte(line), &message); err != nil || len(message.Params.Questions) == 0 {
		r.refuseRequest(id, "invalid cursor/ask_question params")
		return
	}
	request := message.Params
	questions := make([]providers.Question, 0, len(request.Questions))
	// optionIDs maps each question's option labels to Cursor's option IDs.
	optionIDs := make(map[string]map[string]string, len(request.Questions))
	for _, asked := range request.Questions {
		if asked.ID == "" || optionIDs[asked.ID] != nil {
			continue
		}
		question := providers.Question{ID: asked.ID, Text: strings.TrimSpace(asked.Prompt), MultiSelect: asked.AllowMultiple}
		ids := make(map[string]string, len(asked.Options))
		for _, option := range asked.Options {
			if option.ID == "" || strings.TrimSpace(option.Label) == "" {
				continue
			}
			if _, duplicate := ids[option.Label]; duplicate {
				continue
			}
			ids[option.Label] = option.ID
			question.Options = append(question.Options, providers.QuestionOption{Label: option.Label})
		}
		optionIDs[asked.ID] = ids
		questions = append(questions, question)
	}
	if len(questions) == 0 {
		r.refuseRequest(id, "cursor/ask_question has no identified questions")
		return
	}
	key := request.ToolCallID
	if key == "" {
		key = r.nextPermissionKey()
	}
	prompt := r.newQuestionPrompt(key, questions, func(response Response) error {
		return r.writeRPCResult(id, cursorQuestionOutcome(questions, optionIDs, response), nil)
	})
	r.publishInteraction(Interaction{
		ID:        key,
		Kind:      "question",
		Title:     strings.TrimSpace(request.Title),
		Prompt:    questions[0].Text,
		Questions: questions,
		Canceled:  prompt.canceled,
		Respond:   prompt.send,
	})
}

func cursorQuestionOutcome(questions []providers.Question, optionIDs map[string]map[string]string, response Response) map[string]any {
	if response.Cancel {
		return map[string]any{"outcome": map[string]any{"outcome": "skipped", "reason": "The user skipped the questions."}}
	}
	answers := make([]map[string]any, 0, len(questions))
	for _, question := range questions {
		selected := make([]string, 0, len(response.Answers[question.ID].Selected))
		for _, label := range response.Answers[question.ID].Selected {
			selected = append(selected, optionIDs[question.ID][label])
		}
		answers = append(answers, map[string]any{"questionId": question.ID, "selectedOptionIds": selected})
	}
	return map[string]any{"outcome": map[string]any{"outcome": "answered", "answers": answers}}
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (r *Runtime) refuseRequest(id json.RawMessage, message string) {
	if err := r.writeRPCResult(id, nil, &rpcError{Code: -32602, Message: message}); err != nil && !r.Completed() {
		r.fail(err)
	}
}

// writeRPCResult answers an agent request that the SDK does not route.
func (r *Runtime) writeRPCResult(id json.RawMessage, result any, rpcErr *rpcError) error {
	message := map[string]any{"jsonrpc": "2.0", "id": id}
	if rpcErr != nil {
		message["error"] = rpcErr
	} else {
		message["result"] = result
	}
	encoded, err := json.Marshal(message)
	if err != nil {
		return fmt.Errorf("encode %s ACP response: %w", r.config.Agent, err)
	}
	if _, err := r.stdin.Write(append(encoded, '\n')); err != nil {
		return fmt.Errorf("write %s ACP response: %w", r.config.Agent, err)
	}
	return nil
}

// askPendingQuestions publishes the questions of a PendingQuestionTool call
// once it is pending. The run then waits for the answers before it
// completes, and sends them as the next prompt, which completes the call.
func (r *Runtime) askPendingQuestions(id, status string, rawInput any) {
	if status != "pending" {
		return
	}
	questions := pendingToolQuestions(rawInput)
	r.mu.Lock()
	if len(questions) == 0 || r.settled || r.askedCalls[id] {
		r.mu.Unlock()
		return
	}
	if r.askedCalls == nil {
		r.askedCalls = make(map[string]bool)
	}
	r.askedCalls[id] = true
	r.unanswered++
	r.mu.Unlock()

	prompt := r.newQuestionPrompt(id, questions, func(response Response) error {
		return r.answerInNextPrompt(questionsAnswerPrompt(questions, response))
	})
	r.publishInteraction(Interaction{
		ID:        id,
		Kind:      "question",
		Prompt:    questions[0].Text,
		Questions: questions,
		Canceled:  prompt.canceled,
		Respond:   prompt.send,
	})
}

func (r *Runtime) answerInNextPrompt(text string) error {
	r.mu.Lock()
	if r.settled {
		r.mu.Unlock()
		return fmt.Errorf("send %s ACP answers: %w", r.config.Agent, io.ErrClosedPipe)
	}
	r.queued = append(r.queued, text)
	r.unanswered--
	r.mu.Unlock()
	r.signal()
	return nil
}

// pendingToolQuestions reads Antigravity's ask_question input:
// {"questions": [{"question", "options": ["label"], "is_multi_select"}]}.
// The user can always type their own answer, as in Antigravity's own UI.
func pendingToolQuestions(rawInput any) []providers.Question {
	input, ok := rawInput.(map[string]any)
	if !ok {
		return nil
	}
	raw, _ := input["questions"].([]any)
	questions := make([]providers.Question, 0, len(raw))
	for _, item := range raw {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		text, _ := entry["question"].(string)
		text = strings.TrimSpace(text)
		if text == "" {
			continue
		}
		question := providers.Question{ID: fmt.Sprintf("q%d", len(questions)+1), Text: text, AllowText: true}
		question.MultiSelect, _ = entry["is_multi_select"].(bool)
		options, _ := entry["options"].([]any)
		for _, rawOption := range options {
			label, _ := rawOption.(string)
			if strings.TrimSpace(label) == "" || slices.ContainsFunc(question.Options, func(option providers.QuestionOption) bool { return option.Label == label }) {
				continue
			}
			question.Options = append(question.Options, providers.QuestionOption{Label: label})
		}
		questions = append(questions, question)
	}
	return questions
}

// questionsAnswerPrompt is the prompt that answers the questions.
func questionsAnswerPrompt(questions []providers.Question, response Response) string {
	if response.Cancel {
		return "I skipped the questions without answering."
	}
	var b strings.Builder
	for _, question := range questions {
		fmt.Fprintf(&b, "Q: %s\nA: %s\n", question.Text, strings.Join(response.Answers[question.ID].Values(), ", "))
	}
	return strings.TrimSpace(b.String())
}
