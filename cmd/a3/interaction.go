package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/grafana/a3"
)

func unattendedInteractionHandler(context.Context, a3.InteractionEvent) (a3.InteractionResponse, error) {
	return a3.InteractionResponse{Cancel: true}, nil
}

type interactionReplier interface {
	InteractionReply(context.Context, string, a3.InteractionResponse) error
}

type scannedInput struct {
	line string
	err  error
	done bool
}

// forwardInteractiveInput is the sole reader of stdin for `a3 run`. Lines
// answer queued provider interactions before they become ordinary follow-up
// input, preventing two scanners from racing for the same terminal input.
func forwardInteractiveInput(
	ctx context.Context,
	stdin io.Reader,
	input io.WriteCloser,
	conversation interactionReplier,
	interactions <-chan a3.InteractionEvent,
	stderr io.Writer,
) {
	if ctx == nil {
		ctx = context.Background()
	}
	lines := scanInteractiveInput(ctx, stdin)
	var pending []a3.InteractionEvent
	stdinDone := false
	inputClosed := false
	var restoreEcho func() error

	closeInput := func() {
		if inputClosed {
			return
		}
		inputClosed = true
		if err := input.Close(); err != nil {
			fmt.Fprintf(stderr, "close provider input: %v\n", err)
		}
	}
	restoreTerminalEcho := func() {
		if restoreEcho == nil {
			return
		}
		if err := restoreEcho(); err != nil {
			fmt.Fprintf(stderr, "restore terminal echo: %v\n", err)
		}
		restoreEcho = nil
	}
	defer restoreTerminalEcho()
	prepareInteractionInput := func() {
		for len(pending) > 0 && pending[0].Secret {
			restore, err := suppressTerminalEcho(stdin)
			if err == nil {
				restoreEcho = restore
				return
			}
			interaction := pending[0]
			pending = pending[1:]
			fmt.Fprintf(stderr, "secure interaction input %s: %v\n", interaction.ID, err)
			if err := conversation.InteractionReply(ctx, interaction.ID, a3.InteractionResponse{Cancel: true}); err != nil {
				fmt.Fprintf(stderr, "cancel interaction %s: %v\n", interaction.ID, err)
			}
		}
	}
	advanceInteraction := func() {
		restoreTerminalEcho()
		pending = pending[1:]
		prepareInteractionInput()
	}

	for interactions != nil || !stdinDone || len(pending) > 0 {
		// Prefer an already-delivered interaction over an already-scanned line.
		// This makes the next line unambiguously answer the visible prompt.
		if interactions != nil {
			select {
			case interaction, ok := <-interactions:
				if !ok {
					interactions = nil
					continue
				}
				if interaction.Status == a3.StatusRunning {
					pending = append(pending, interaction)
					if len(pending) == 1 {
						prepareInteractionInput()
					}
				}
				continue
			default:
			}
		}

		if stdinDone && len(pending) > 0 {
			interaction := pending[0]
			if err := conversation.InteractionReply(ctx, interaction.ID, a3.InteractionResponse{Cancel: true}); err != nil {
				fmt.Fprintf(stderr, "cancel interaction %s: %v\n", interaction.ID, err)
			}
			advanceInteraction()
			continue
		}

		select {
		case <-ctx.Done():
			return
		case interaction, ok := <-interactions:
			if !ok {
				interactions = nil
				continue
			}
			if interaction.Status == a3.StatusRunning {
				pending = append(pending, interaction)
				if len(pending) == 1 {
					prepareInteractionInput()
				}
			}
		case next, ok := <-lines:
			if !ok {
				lines = nil
				stdinDone = true
				closeInput()
				continue
			}
			if next.err != nil {
				fmt.Fprintf(stderr, "read interactive input: %v\n", next.err)
			}
			if next.done {
				lines = nil
				stdinDone = true
				closeInput()
				continue
			}
			if len(pending) == 0 {
				if _, err := io.WriteString(input, next.line); err != nil {
					fmt.Fprintf(stderr, "write provider input: %v\n", err)
					return
				}
				continue
			}

			interaction := pending[0]
			response, err := parseInteractionResponse(interaction, next.line)
			if err == nil {
				err = conversation.InteractionReply(ctx, interaction.ID, response)
			}
			if err == nil {
				advanceInteraction()
				continue
			}
			fmt.Fprintf(stderr, "interaction reply: %v\n", err)
			if !errors.Is(err, a3.ErrInteractionInvalid) {
				advanceInteraction()
			}
		}
	}
	closeInput()
}

func scanInteractiveInput(ctx context.Context, r io.Reader) <-chan scannedInput {
	out := make(chan scannedInput)
	go func() {
		defer close(out)
		scanner := bufio.NewScanner(r)
		for scanner.Scan() {
			select {
			case out <- scannedInput{line: scanner.Text()}:
			case <-ctx.Done():
				return
			}
		}
		next := scannedInput{err: scanner.Err(), done: true}
		select {
		case out <- next:
		case <-ctx.Done():
		}
	}()
	return out
}

func parseInteractionResponse(interaction a3.InteractionEvent, line string) (a3.InteractionResponse, error) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "/cancel" {
		return a3.InteractionResponse{Cancel: true}, nil
	}
	if trimmed == "" {
		return a3.InteractionResponse{}, fmt.Errorf("%w: response is empty", a3.ErrInteractionInvalid)
	}

	if interaction.Kind == a3.InteractionKindQuestion {
		if len(interaction.Questions) == 1 {
			question := interaction.Questions[0]
			single := questionInteraction(question)
			answer, err := parseInteractionResponse(single, line)
			if err != nil {
				return a3.InteractionResponse{}, err
			}
			return a3.InteractionResponse{Answers: map[string]a3.QuestionAnswer{question.ID: {Selected: answer.ChoiceIDs, Text: answer.Text}}}, nil
		}
		var answers map[string]a3.QuestionAnswer
		decoder := json.NewDecoder(strings.NewReader(line))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&answers); err != nil {
			return a3.InteractionResponse{}, fmt.Errorf("%w: reply with a JSON object keyed by question ID, or /cancel", a3.ErrInteractionInvalid)
		}
		var extra any
		if err := decoder.Decode(&extra); err != io.EOF {
			return a3.InteractionResponse{}, fmt.Errorf("%w: reply with one JSON object", a3.ErrInteractionInvalid)
		}
		if err := a3.ValidateQuestionAnswers(interaction.Questions, answers); err != nil {
			return a3.InteractionResponse{}, err
		}
		return a3.InteractionResponse{Answers: answers}, nil
	}

	if len(interaction.Choices) > 0 {
		choiceIDs, ok := selectedChoiceIDs(interaction.Choices, trimmed)
		if ok {
			if !interaction.Multiple && len(choiceIDs) > 1 {
				return a3.InteractionResponse{}, fmt.Errorf("%w: select one choice", a3.ErrInteractionInvalid)
			}
			return a3.InteractionResponse{ChoiceIDs: choiceIDs}, nil
		}
	}
	if interaction.AllowText {
		return a3.InteractionResponse{Text: line}, nil
	}
	return a3.InteractionResponse{}, fmt.Errorf("%w: choose one of the listed responses", a3.ErrInteractionInvalid)
}

func selectedChoiceIDs(choices []a3.InteractionChoice, value string) ([]string, bool) {
	parts := strings.Split(value, ",")
	selected := make([]string, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		id, ok := selectedChoiceID(choices, part)
		if !ok {
			return nil, false
		}
		if _, duplicate := seen[id]; duplicate {
			continue
		}
		seen[id] = struct{}{}
		selected = append(selected, id)
	}
	return selected, len(selected) > 0
}

func selectedChoiceID(choices []a3.InteractionChoice, value string) (string, bool) {
	if number, err := strconv.Atoi(value); err == nil && number >= 1 && number <= len(choices) {
		return choices[number-1].ID, true
	}
	for _, choice := range choices {
		if value == choice.ID {
			return choice.ID, true
		}
	}
	return "", false
}

func questionInteraction(question a3.InteractionQuestion) a3.InteractionEvent {
	event := a3.InteractionEvent{Kind: a3.InteractionKindSelection, AllowText: question.AllowText, Multiple: question.MultiSelect}
	for _, choice := range question.Options {
		event.Choices = append(event.Choices, a3.InteractionChoice{ID: choice.Label, Label: choice.Label, Description: choice.Description})
	}
	return event
}
