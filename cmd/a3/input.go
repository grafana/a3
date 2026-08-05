package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"

	"github.com/grafana/a3"
)

type cliTerminalReader interface {
	ReadLine(context.Context, bool) (string, error)
}

type cliInputConversation interface {
	Input() io.WriteCloser
	Stream(context.Context) <-chan a3.StreamEvent
	RespondInteraction(context.Context, a3.InteractionResponse) error
}

func cliInteractionMode(command string, provider a3.Provider, stdin io.Reader, cfg runConfig) a3.InteractionMode {
	if command != "run" || provider != a3.Claude && provider != a3.Codex && provider != a3.Pi {
		return a3.InteractionDeny
	}
	isTerminal := cfg.stdinIsTerminal
	if isTerminal == nil {
		isTerminal = isCLIStdinTerminal
	}
	if !isTerminal(stdin) {
		return a3.InteractionDeny
	}
	return a3.InteractionRelay
}

func cliTerminalReaderFor(stdin io.Reader, cfg runConfig) cliTerminalReader {
	if cfg.newTerminalReader != nil {
		return cfg.newTerminalReader(stdin)
	}
	if isCLIStdinTerminal(stdin) {
		if reader := newFileCLITerminalReader(stdin); reader != nil {
			return reader
		}
	}
	return newBufferedCLITerminalReader(stdin)
}

type cliInputArbiter struct {
	run    cliInputConversation
	reader cliTerminalReader
	stderr io.Writer
	relay  bool
	input  io.WriteCloser

	closeInputOnce sync.Once
	closeInputErr  error

	mu           sync.Mutex
	pending      []a3.InteractionEvent
	terminal     map[string]struct{}
	current      string
	readCancel   context.CancelFunc
	streamClosed bool
	wake         chan struct{}
	deferred     []string
}

func newCLIInputArbiter(run cliInputConversation, reader cliTerminalReader, stderr io.Writer, relay bool) *cliInputArbiter {
	return &cliInputArbiter{
		run: run, reader: reader, stderr: stderr, relay: relay,
		input: run.Input(), terminal: make(map[string]struct{}), wake: make(chan struct{}, 1),
	}
}

func (a *cliInputArbiter) Run(ctx context.Context) (runErr error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer func() {
		if err := a.closeInput(); err != nil {
			runErr = errors.Join(runErr, fmt.Errorf("close conversation input: %w", err))
		}
	}()
	if closer, ok := a.reader.(io.Closer); ok {
		defer func() {
			if err := closer.Close(); err != nil {
				runErr = errors.Join(runErr, fmt.Errorf("close terminal input: %w", err))
			}
		}()
	}

	if !a.relay {
		return a.forward(ctx)
	}

	watchDone := make(chan struct{})
	watchReady := make(chan struct{})
	go func() {
		defer close(watchDone)
		a.watchInteractions(ctx, watchReady)
	}()
	select {
	case <-watchReady:
	case <-ctx.Done():
		return nil
	}
	defer func() {
		cancel()
		<-watchDone
	}()

	eof := false
	for {
		interaction, ok, streamClosed := a.nextInteraction()
		if ok {
			if eof {
				if err := a.respondSafeDenial(ctx, interaction); err != nil {
					return err
				}
				a.finishInteraction(interaction.ID)
				continue
			}

			ended, err := a.handleInteraction(ctx, interaction)
			a.finishInteraction(interaction.ID)
			if errors.Is(err, io.EOF) {
				eof = true
				a.closeInput()
				if denyErr := a.respondSafeDenial(ctx, interaction); denyErr != nil {
					return denyErr
				}
				continue
			}
			if err != nil {
				if errors.Is(err, context.Canceled) && (ctx.Err() != nil || a.isTerminal(interaction.ID)) {
					continue
				}
				return err
			}
			if ended {
				continue
			}
			continue
		}
		if streamClosed {
			return nil
		}
		if eof {
			if err := a.waitForWake(ctx); err != nil {
				return nil
			}
			continue
		}
		if line, ok := a.nextDeferredLine(); ok {
			if _, err := io.WriteString(a.input, line+"\n"); err != nil {
				return fmt.Errorf("forward terminal input: %w", err)
			}
			continue
		}

		line, err := a.readOrdinaryLine(ctx)
		if errors.Is(err, context.Canceled) {
			if ctx.Err() != nil {
				return nil
			}
			continue
		}
		if errors.Is(err, io.EOF) {
			eof = true
			a.closeInput()
			continue
		}
		if err != nil {
			return fmt.Errorf("read terminal input: %w", err)
		}
		pending, closed := a.ordinaryReadDisposition()
		if pending {
			a.deferred = append(a.deferred, line)
			continue
		}
		if closed {
			return nil
		}
		if _, err := io.WriteString(a.input, line+"\n"); err != nil {
			return fmt.Errorf("forward terminal input: %w", err)
		}
	}
}

func (a *cliInputArbiter) forward(ctx context.Context) error {
	for {
		line, err := a.reader.ReadLine(ctx, false)
		if errors.Is(err, context.Canceled) && ctx.Err() != nil {
			return nil
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read input: %w", err)
		}
		if _, err := io.WriteString(a.input, line+"\n"); err != nil {
			return fmt.Errorf("forward input: %w", err)
		}
	}
}

func (a *cliInputArbiter) watchInteractions(ctx context.Context, ready chan<- struct{}) {
	stream := a.run.Stream(ctx)
	readyOnce := sync.Once{}
	for event := range stream {
		interaction, ok := event.(a3.InteractionEvent)
		if ok {
			a.observeInteraction(interaction)
		}
		readyOnce.Do(func() { close(ready) })
	}
	readyOnce.Do(func() { close(ready) })
	a.mu.Lock()
	a.streamClosed = true
	cancelRead := a.readCancel
	shouldCancel := a.current == ""
	a.mu.Unlock()
	if cancelRead != nil && shouldCancel {
		cancelRead()
	}
	a.notify()
}

func (a *cliInputArbiter) observeInteraction(event a3.InteractionEvent) {
	a.mu.Lock()
	if event.State == a3.InteractionStatePending {
		if _, closed := a.terminal[event.ID]; !closed && !a.hasInteractionLocked(event.ID) {
			a.pending = append(a.pending, event)
		}
	} else {
		a.terminal[event.ID] = struct{}{}
		for index := range a.pending {
			if a.pending[index].ID == event.ID {
				a.pending = append(a.pending[:index], a.pending[index+1:]...)
				break
			}
		}
	}
	shouldCancel := a.readCancel != nil && (a.current == "" || a.current == event.ID && event.State != a3.InteractionStatePending)
	cancelRead := a.readCancel
	a.mu.Unlock()
	if shouldCancel {
		cancelRead()
	}
	a.notify()
}

func (a *cliInputArbiter) hasInteractionLocked(id string) bool {
	if a.current == id {
		return true
	}
	for _, event := range a.pending {
		if event.ID == id {
			return true
		}
	}
	return false
}

func (a *cliInputArbiter) ordinaryReadDisposition() (pending, closed bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.pending) > 0, a.streamClosed
}

func (a *cliInputArbiter) nextDeferredLine() (string, bool) {
	if len(a.deferred) == 0 {
		return "", false
	}
	line := a.deferred[0]
	a.deferred = a.deferred[1:]
	return line, true
}

func (a *cliInputArbiter) nextInteraction() (a3.InteractionEvent, bool, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for len(a.pending) > 0 {
		event := a.pending[0]
		a.pending = a.pending[1:]
		if _, closed := a.terminal[event.ID]; closed {
			continue
		}
		a.current = event.ID
		return event, true, a.streamClosed
	}
	return a3.InteractionEvent{}, false, a.streamClosed
}

func (a *cliInputArbiter) finishInteraction(id string) {
	a.mu.Lock()
	if a.current == id {
		a.current = ""
	}
	a.mu.Unlock()
}

func (a *cliInputArbiter) isTerminal(id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, ok := a.terminal[id]
	return ok
}

func (a *cliInputArbiter) waitForWake(ctx context.Context) error {
	select {
	case <-a.wake:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (a *cliInputArbiter) notify() {
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

func (a *cliInputArbiter) readOrdinaryLine(ctx context.Context) (string, error) {
	readCtx, cancel := context.WithCancel(ctx)
	a.mu.Lock()
	if len(a.pending) > 0 || a.streamClosed {
		a.mu.Unlock()
		cancel()
		return "", context.Canceled
	}
	a.readCancel = cancel
	a.mu.Unlock()
	line, err := a.reader.ReadLine(readCtx, false)
	a.clearReadCancel(cancel)
	return strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r"), err
}

func (a *cliInputArbiter) readLine(ctx context.Context, secret bool) (string, error) {
	readCtx, cancel := context.WithCancel(ctx)
	a.mu.Lock()
	if _, closed := a.terminal[a.current]; a.current != "" && closed {
		a.mu.Unlock()
		cancel()
		return "", context.Canceled
	}
	a.readCancel = cancel
	a.mu.Unlock()
	line, err := a.reader.ReadLine(readCtx, secret)
	a.clearReadCancel(cancel)
	return strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r"), err
}

func (a *cliInputArbiter) clearReadCancel(cancel context.CancelFunc) {
	a.mu.Lock()
	a.readCancel = nil
	a.mu.Unlock()
	cancel()
}

func (a *cliInputArbiter) handleInteraction(ctx context.Context, event a3.InteractionEvent) (bool, error) {
	a.renderInteraction(event)
	for {
		response, err := a.promptResponse(ctx, event)
		if err != nil {
			return false, err
		}
		err = a.run.RespondInteraction(ctx, response)
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, a3.ErrInteractionClosed):
			return true, nil
		case errors.Is(err, a3.ErrInteractionInvalidResponse):
			fmt.Fprintf(a.stderr, "invalid response: %v\n", err)
			continue
		default:
			return false, fmt.Errorf("respond to interaction: %w", err)
		}
	}
}

func (a *cliInputArbiter) renderInteraction(event a3.InteractionEvent) {
	if event.Title != "" {
		fmt.Fprintln(a.stderr, event.Title)
	}
	if event.Message != "" && event.Message != event.Title {
		fmt.Fprintln(a.stderr, event.Message)
	}
	for _, value := range []struct {
		label string
		value string
	}{
		{label: "Tool", value: event.Context.Tool},
		{label: "Command", value: event.Context.Command},
		{label: "Working directory", value: event.Context.Workdir},
		{label: "Reason", value: event.Context.Reason},
		{label: "Details", value: event.Context.Detail},
	} {
		if value.value != "" {
			fmt.Fprintf(a.stderr, "%s: %s\n", value.label, value.value)
		}
	}
}

func (a *cliInputArbiter) promptResponse(ctx context.Context, event a3.InteractionEvent) (a3.InteractionResponse, error) {
	response := a3.InteractionResponse{ID: event.ID}
	if len(event.Decisions) > 0 {
		selected, cancel, err := a.promptDecision(ctx, event.Decisions)
		if err != nil {
			return response, err
		}
		if cancel {
			response.Cancel = true
			return response, nil
		}
		response.DecisionID = selected
	}
	for _, question := range event.Questions {
		answer, cancel, err := a.promptQuestion(ctx, question)
		if err != nil {
			return response, err
		}
		if cancel {
			return a3.InteractionResponse{ID: event.ID, Cancel: true}, nil
		}
		if answer != nil {
			response.Answers = append(response.Answers, *answer)
		}
	}
	return response, nil
}

func (a *cliInputArbiter) promptDecision(ctx context.Context, decisions []a3.InteractionDecision) (string, bool, error) {
	for index, decision := range decisions {
		description := ""
		if decision.Description != "" {
			description = " — " + decision.Description
		}
		fmt.Fprintf(a.stderr, "  %d) %s%s\n", index+1, decision.Label, description)
	}
	fmt.Fprintln(a.stderr, "  0) Cancel")
	for {
		fmt.Fprint(a.stderr, "Choice: ")
		line, err := a.readLine(ctx, false)
		if err != nil {
			return "", false, err
		}
		choice, err := strconv.Atoi(strings.TrimSpace(line))
		if err == nil && choice == 0 {
			return "", true, nil
		}
		if err == nil && choice > 0 && choice <= len(decisions) {
			return decisions[choice-1].ID, false, nil
		}
		fmt.Fprintln(a.stderr, "invalid choice; enter a listed number")
	}
}

func (a *cliInputArbiter) promptQuestion(ctx context.Context, question a3.InteractionQuestion) (*a3.InteractionAnswer, bool, error) {
	switch question.Kind {
	case a3.InteractionQuestionText, a3.InteractionQuestionEditor, a3.InteractionQuestionSecret:
		for {
			fmt.Fprintf(a.stderr, "%s (0 to cancel): ", question.Prompt)
			line, err := a.readLine(ctx, question.Kind == a3.InteractionQuestionSecret)
			if question.Kind == a3.InteractionQuestionSecret {
				fmt.Fprintln(a.stderr)
			}
			if err != nil {
				return nil, false, err
			}
			if line == "0" {
				return nil, true, nil
			}
			if question.Required && line == "" {
				fmt.Fprintln(a.stderr, "invalid choice; a value is required")
				continue
			}
			if !question.Required && line == "" {
				return nil, false, nil
			}
			return &a3.InteractionAnswer{QuestionID: question.ID, Values: []string{line}}, false, nil
		}
	case a3.InteractionQuestionConfirm:
		fmt.Fprintln(a.stderr, question.Prompt)
		fmt.Fprintln(a.stderr, "  1) Yes")
		fmt.Fprintln(a.stderr, "  2) No")
		fmt.Fprintln(a.stderr, "  0) Cancel")
		for {
			fmt.Fprint(a.stderr, "Choice: ")
			line, err := a.readLine(ctx, false)
			if err != nil {
				return nil, false, err
			}
			switch strings.TrimSpace(line) {
			case "0":
				return nil, true, nil
			case "1":
				return &a3.InteractionAnswer{QuestionID: question.ID, Values: []string{"true"}}, false, nil
			case "2":
				return &a3.InteractionAnswer{QuestionID: question.ID, Values: []string{"false"}}, false, nil
			default:
				fmt.Fprintln(a.stderr, "invalid choice; enter 0, 1, or 2")
			}
		}
	case a3.InteractionQuestionSelect, a3.InteractionQuestionMultiSelect:
		return a.promptOptions(ctx, question)
	default:
		return nil, false, fmt.Errorf("unsupported interaction question kind %q", question.Kind)
	}
}

func (a *cliInputArbiter) promptOptions(ctx context.Context, question a3.InteractionQuestion) (*a3.InteractionAnswer, bool, error) {
	fmt.Fprintln(a.stderr, question.Prompt)
	for index, option := range question.Options {
		description := ""
		if option.Description != "" {
			description = " — " + option.Description
		}
		fmt.Fprintf(a.stderr, "  %d) %s%s\n", index+1, option.Label, description)
	}
	fmt.Fprintln(a.stderr, "  0) Cancel")
	for {
		prompt := "Choice: "
		if question.Kind == a3.InteractionQuestionMultiSelect {
			prompt = "Choices (comma-separated): "
		}
		fmt.Fprint(a.stderr, prompt)
		line, err := a.readLine(ctx, false)
		if err != nil {
			return nil, false, err
		}
		line = strings.TrimSpace(line)
		if line == "0" {
			return nil, true, nil
		}
		if line == "" && !question.Required && question.Kind == a3.InteractionQuestionMultiSelect {
			return &a3.InteractionAnswer{QuestionID: question.ID}, false, nil
		}
		parts := []string{line}
		if question.Kind == a3.InteractionQuestionMultiSelect {
			parts = strings.Split(line, ",")
		}
		values := make([]string, 0, len(parts))
		seen := make(map[int]struct{}, len(parts))
		valid := true
		for _, part := range parts {
			choice, parseErr := strconv.Atoi(strings.TrimSpace(part))
			if parseErr != nil || choice <= 0 || choice > len(question.Options) {
				valid = false
				break
			}
			if _, duplicate := seen[choice]; duplicate {
				valid = false
				break
			}
			seen[choice] = struct{}{}
			values = append(values, question.Options[choice-1].ID)
		}
		if valid && (question.Kind == a3.InteractionQuestionMultiSelect || len(values) == 1) {
			return &a3.InteractionAnswer{QuestionID: question.ID, Values: values}, false, nil
		}
		fmt.Fprintln(a.stderr, "invalid choice; enter listed numbers")
	}
}

func (a *cliInputArbiter) respondSafeDenial(ctx context.Context, event a3.InteractionEvent) error {
	response := a3.InteractionResponse{ID: event.ID, Cancel: true}
	for _, decision := range event.Decisions {
		if decision.Effect == a3.InteractionDecisionDeny {
			response.Cancel = false
			response.DecisionID = decision.ID
			break
		}
	}
	err := a.run.RespondInteraction(ctx, response)
	if err == nil || errors.Is(err, a3.ErrInteractionClosed) {
		return nil
	}
	return fmt.Errorf("deny interaction after input closed: %w", err)
}

func (a *cliInputArbiter) closeInput() error {
	a.closeInputOnce.Do(func() { a.closeInputErr = a.input.Close() })
	return a.closeInputErr
}

type bufferedCLITerminalReader struct {
	lines      chan cliTerminalLine
	done       chan struct{}
	workerDone chan struct{}
	closeOnce  sync.Once
	closer     io.Closer
	closeErr   error
}

type cliTerminalLine struct {
	text string
	err  error
}

func newBufferedCLITerminalReader(reader io.Reader) *bufferedCLITerminalReader {
	result := &bufferedCLITerminalReader{
		lines: make(chan cliTerminalLine, 1), done: make(chan struct{}), workerDone: make(chan struct{}),
	}
	result.closer, _ = reader.(io.Closer)
	go func() {
		defer close(result.workerDone)
		defer close(result.lines)
		scanner := bufio.NewScanner(reader)
		for scanner.Scan() {
			select {
			case result.lines <- cliTerminalLine{text: scanner.Text()}:
			case <-result.done:
				return
			}
		}
		if err := scanner.Err(); err != nil {
			select {
			case result.lines <- cliTerminalLine{err: err}:
			case <-result.done:
			}
		}
	}()
	return result
}

func (r *bufferedCLITerminalReader) ReadLine(ctx context.Context, _ bool) (string, error) {
	select {
	case line, ok := <-r.lines:
		if !ok {
			return "", io.EOF
		}
		return line.text, line.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (r *bufferedCLITerminalReader) Close() error {
	r.closeOnce.Do(func() {
		close(r.done)
		if r.closer != nil {
			r.closeErr = r.closer.Close()
		}
	})
	<-r.workerDone
	return r.closeErr
}
