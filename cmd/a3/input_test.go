package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/grafana/a3"
)

func TestCLIInteractionMode(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		command  string
		provider a3.Provider
		tty      bool
		want     a3.InteractionMode
	}{
		{name: "interactive Claude run", command: "run", provider: a3.Claude, tty: true, want: a3.InteractionRelay},
		{name: "interactive Codex run", command: "run", provider: a3.Codex, tty: true, want: a3.InteractionRelay},
		{name: "interactive Pi run", command: "run", provider: a3.Pi, tty: true, want: a3.InteractionRelay},
		{name: "ask remains unattended", command: "ask", provider: a3.Claude, tty: true, want: a3.InteractionDeny},
		{name: "piped run remains unattended", command: "run", provider: a3.Claude, want: a3.InteractionDeny},
		{name: "unsupported provider remains unattended", command: "run", provider: a3.Gemini, tty: true, want: a3.InteractionDeny},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			stdin := strings.NewReader("")
			cfg := runConfig{stdinIsTerminal: func(io.Reader) bool { return tt.tty }}
			if got := cliInteractionMode(tt.command, tt.provider, stdin, cfg); got != tt.want {
				t.Fatalf("cliInteractionMode() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCLIInputArbiterInterruptsForwardReadForInteraction(t *testing.T) {
	t.Parallel()

	reader := newScriptedTerminalReader()
	run := newFakeCLIInputConversation()
	run.events <- a3.ConversationEvent{State: a3.ConversationStateRunning}
	var stderr bytes.Buffer
	arbiter := newCLIInputArbiter(run, reader, &stderr, true)

	done := make(chan error, 1)
	go func() { done <- arbiter.Run(context.Background()) }()
	reader.waitForRead(t)

	run.events <- permissionInteraction("interaction-private", "decision-private")
	reader.waitForRead(t)
	reader.addLine("1")

	var response a3.InteractionResponse
	select {
	case response = <-run.response:
	case err := <-done:
		t.Fatalf("arbiter exited before response: %v; stderr = %q; input = %q", err, stderr.String(), run.input.String())
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for interaction response; stderr = %q; input = %q", stderr.String(), run.input.String())
	}
	if response.ID != "interaction-private" || response.DecisionID != "decision-private" {
		t.Fatalf("response = %#v", response)
	}
	close(run.events)
	if err := waitCLIArbiter(t, done); err != nil {
		t.Fatal(err)
	}
	if reader.maxConcurrentReads() != 1 {
		t.Fatalf("concurrent terminal reads = %d, want 1", reader.maxConcurrentReads())
	}
}

func TestCLIInputArbiterNeverUsesSlippedOrdinaryLineAsApproval(t *testing.T) {
	t.Parallel()

	reader := newStubbornTerminalReader("1", "2")
	run := newFakeCLIInputConversation()
	run.events <- a3.ConversationEvent{State: a3.ConversationStateRunning}
	arbiter := newCLIInputArbiter(run, reader, io.Discard, true)
	done := make(chan error, 1)
	go func() { done <- arbiter.Run(context.Background()) }()
	reader.waitForFirstRead(t)

	run.events <- permissionInteraction("interaction", "allow-id")
	reader.waitForFirstCancellation(t)
	reader.releaseFirstRead()

	response := run.waitForResponse(t)
	if response.DecisionID != "deny-id" {
		t.Fatalf("response = %#v; ordinary line was reused as approval", response)
	}
	waitForCLIInput(t, run.input, "1\n")
	close(run.events)
	if err := waitCLIArbiter(t, done); err != nil {
		t.Fatal(err)
	}
}

func TestCLIInputArbiterRendersLabelsAndRetriesLocally(t *testing.T) {
	t.Parallel()

	reader := newScriptedTerminalReader("99", "1")
	run := newFakeCLIInputConversation()
	var stderr bytes.Buffer
	run.events <- permissionInteraction("opaque-interaction-id", "opaque-decision-id")
	close(run.events)

	err := newCLIInputArbiter(run, reader, &stderr, true).Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	response := run.onlyResponse(t)
	if response.DecisionID != "opaque-decision-id" {
		t.Fatalf("response = %#v", response)
	}
	output := stderr.String()
	for _, want := range []string{"Run command", "Allow once", "Deny", "Cancel", "invalid choice"} {
		if !strings.Contains(output, want) {
			t.Fatalf("stderr = %q, want %q", output, want)
		}
	}
	for _, private := range []string{"opaque-interaction-id", "opaque-decision-id"} {
		if strings.Contains(output, private) {
			t.Fatalf("stderr leaked opaque ID %q: %q", private, output)
		}
	}
	if len(run.responses()) != 1 {
		t.Fatalf("provider responses = %d, want one after local retry", len(run.responses()))
	}
}

func TestCLIInputArbiterAnswersTextSelectAndSecretQuestions(t *testing.T) {
	t.Parallel()

	reader := newScriptedTerminalReader("Ada", "2", "s3cr3t")
	run := newFakeCLIInputConversation()
	var stderr bytes.Buffer
	run.events <- a3.InteractionEvent{
		ID: "interaction", Provider: a3.Codex, Kind: a3.InteractionKindQuestion,
		State: a3.InteractionStatePending, Title: "More information",
		Questions: []a3.InteractionQuestion{
			{ID: "name", Prompt: "Name", Kind: a3.InteractionQuestionText, Required: true},
			{ID: "region", Prompt: "Region", Kind: a3.InteractionQuestionSelect, Required: true, Options: []a3.InteractionOption{
				{ID: "west-id", Label: "West"}, {ID: "east-id", Label: "East"},
			}},
			{ID: "token", Prompt: "Token", Kind: a3.InteractionQuestionSecret, Required: true},
		},
	}
	close(run.events)

	if err := newCLIInputArbiter(run, reader, &stderr, true).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	response := run.onlyResponse(t)
	want := []a3.InteractionAnswer{
		{QuestionID: "name", Values: []string{"Ada"}},
		{QuestionID: "region", Values: []string{"east-id"}},
		{QuestionID: "token", Values: []string{"s3cr3t"}},
	}
	if !equalInteractionAnswers(response.Answers, want) {
		t.Fatalf("answers = %#v, want %#v", response.Answers, want)
	}
	if got := reader.secretReads(); got != 1 {
		t.Fatalf("secret reads = %d, want 1", got)
	}
	if strings.Contains(stderr.String(), "s3cr3t") {
		t.Fatalf("stderr leaked secret: %q", stderr.String())
	}
	if !strings.Contains(stderr.String(), "West") || !strings.Contains(stderr.String(), "East") {
		t.Fatalf("stderr does not render option labels: %q", stderr.String())
	}
}

func TestCLIInputArbiterAnswersConfirmMultiSelectAndEditorQuestions(t *testing.T) {
	t.Parallel()

	reader := newScriptedTerminalReader("2", "1, 3", "release notes")
	run := newFakeCLIInputConversation()
	run.events <- a3.InteractionEvent{
		ID: "form", Provider: a3.Claude, Kind: a3.InteractionKindForm,
		State: a3.InteractionStatePending, Title: "Release form",
		Questions: []a3.InteractionQuestion{
			{ID: "publish", Prompt: "Publish?", Kind: a3.InteractionQuestionConfirm, Required: true},
			{ID: "targets", Prompt: "Targets", Kind: a3.InteractionQuestionMultiSelect, Required: true, Options: []a3.InteractionOption{
				{ID: "linux", Label: "Linux"}, {ID: "mac", Label: "macOS"}, {ID: "windows", Label: "Windows"},
			}},
			{ID: "notes", Prompt: "Notes", Kind: a3.InteractionQuestionEditor},
		},
	}
	close(run.events)

	if err := newCLIInputArbiter(run, reader, io.Discard, true).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []a3.InteractionAnswer{
		{QuestionID: "publish", Values: []string{"false"}},
		{QuestionID: "targets", Values: []string{"linux", "windows"}},
		{QuestionID: "notes", Values: []string{"release notes"}},
	}
	if got := run.onlyResponse(t).Answers; !equalInteractionAnswers(got, want) {
		t.Fatalf("answers = %#v, want %#v", got, want)
	}
}

func TestCLIInputArbiterRetriesProviderValidationLocally(t *testing.T) {
	t.Parallel()

	reader := newScriptedTerminalReader("1", "2")
	run := newFakeCLIInputConversation()
	run.responseErrors = []error{a3.ErrInteractionInvalidResponse, nil}
	run.events <- permissionInteraction("interaction", "allow")
	close(run.events)
	var stderr bytes.Buffer

	if err := newCLIInputArbiter(run, reader, &stderr, true).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	responses := run.responses()
	if len(responses) != 2 || responses[0].DecisionID != "allow" || responses[1].DecisionID != "deny-id" {
		t.Fatalf("responses = %#v", responses)
	}
	if !strings.Contains(stderr.String(), "invalid response") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestCLIInputArbiterQueuesInteractionsInStreamOrder(t *testing.T) {
	t.Parallel()

	reader := newScriptedTerminalReader("1", "2")
	run := newFakeCLIInputConversation()
	run.events <- permissionInteraction("first", "first-allow")
	second := permissionInteraction("second", "second-allow")
	second.Decisions[1].ID = "second-deny"
	run.events <- second
	close(run.events)

	if err := newCLIInputArbiter(run, reader, io.Discard, true).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	responses := run.responses()
	if len(responses) != 2 || responses[0].ID != "first" || responses[1].ID != "second" {
		t.Fatalf("responses = %#v", responses)
	}
	if responses[1].DecisionID != "second-deny" {
		t.Fatalf("second response = %#v", responses[1])
	}
}

func TestCLIInputArbiterCancellationAndEOFUseSafeDenial(t *testing.T) {
	t.Parallel()

	t.Run("explicit cancellation", func(t *testing.T) {
		reader := newScriptedTerminalReader("0")
		run := newFakeCLIInputConversation()
		run.events <- permissionInteraction("interaction", "allow")
		close(run.events)
		if err := newCLIInputArbiter(run, reader, io.Discard, true).Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		if response := run.onlyResponse(t); !response.Cancel {
			t.Fatalf("response = %#v, want cancellation", response)
		}
	})

	t.Run("EOF chooses native denial", func(t *testing.T) {
		reader := newScriptedTerminalReader()
		reader.addError(io.EOF)
		run := newFakeCLIInputConversation()
		event := permissionInteraction("interaction", "allow")
		event.Decisions[1].ID = "deny"
		run.events <- event
		close(run.events)
		if err := newCLIInputArbiter(run, reader, io.Discard, true).Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		response := run.onlyResponse(t)
		if response.Cancel || response.DecisionID != "deny" {
			t.Fatalf("response = %#v, want deny decision", response)
		}
		if !run.input.Closed() {
			t.Fatal("conversation input remains open after EOF")
		}
	})
}

func TestCLIInputArbiterDeniesInteractionArrivingAfterEOF(t *testing.T) {
	t.Parallel()

	reader := newScriptedTerminalReader()
	reader.addError(io.EOF)
	run := newFakeCLIInputConversation()
	run.events <- a3.ConversationEvent{State: a3.ConversationStateRunning}
	arbiter := newCLIInputArbiter(run, reader, io.Discard, true)
	done := make(chan error, 1)
	go func() { done <- arbiter.Run(context.Background()) }()

	waitForCLIInputClosed(t, run.input)
	event := permissionInteraction("late", "allow")
	event.Decisions[1].ID = "deny"
	run.events <- event
	response := run.waitForResponse(t)
	if response.ID != "late" || response.DecisionID != "deny" || response.Cancel {
		t.Fatalf("response = %#v", response)
	}
	close(run.events)
	if err := waitCLIArbiter(t, done); err != nil {
		t.Fatal(err)
	}
}

func TestCLIInputArbiterDropsProviderTerminalizedPrompt(t *testing.T) {
	t.Parallel()

	reader := newScriptedTerminalReader()
	run := newFakeCLIInputConversation()
	run.events <- permissionInteraction("interaction", "allow")
	arbiter := newCLIInputArbiter(run, reader, io.Discard, true)
	done := make(chan error, 1)
	go func() { done <- arbiter.Run(context.Background()) }()
	reader.waitForRead(t)

	terminal := permissionInteraction("interaction", "allow")
	terminal.State = a3.InteractionStateCanceled
	run.events <- terminal
	close(run.events)
	if err := waitCLIArbiter(t, done); err != nil {
		t.Fatal(err)
	}
	if responses := run.responses(); len(responses) != 0 {
		t.Fatalf("responses = %#v, want none", responses)
	}
}

func TestCLIInputArbiterForwardsOrdinaryInput(t *testing.T) {
	t.Parallel()

	reader := newScriptedTerminalReader("hello", "bye")
	reader.addError(io.EOF)
	run := newFakeCLIInputConversation()
	if err := newCLIInputArbiter(run, reader, io.Discard, false).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := run.input.String(); got != "hello\nbye\n" {
		t.Fatalf("stdin = %q", got)
	}
	if !run.input.Closed() {
		t.Fatal("conversation input remains open")
	}
}

func TestCLIInputArbiterReportsConversationInputCloseFailure(t *testing.T) {
	t.Parallel()

	wantErr := errors.New("close conversation input")
	reader := newScriptedTerminalReader()
	reader.addError(io.EOF)
	run := newFakeCLIInputConversation()
	run.input.closeErr = wantErr
	err := newCLIInputArbiter(run, reader, io.Discard, false).Run(context.Background())
	if !errors.Is(err, wantErr) {
		t.Fatalf("Run error = %v, want %v", err, wantErr)
	}
}

func TestCLIInputArbiterCancellationClosesBlockedPipeReader(t *testing.T) {
	t.Parallel()

	pipeReader, pipeWriter := io.Pipe()
	defer func() { _ = pipeWriter.Close() }()
	run := newFakeCLIInputConversation()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- newCLIInputArbiter(run, newBufferedCLITerminalReader(pipeReader), io.Discard, false).Run(ctx)
	}()
	cancel()
	if err := waitCLIArbiter(t, done); err != nil {
		t.Fatal(err)
	}
	if !run.input.Closed() {
		t.Fatal("conversation input remains open after cancellation")
	}
	if _, err := pipeWriter.Write([]byte("late")); err == nil {
		t.Fatal("pipe writer remained open after arbiter cancellation")
	}
}

func TestBufferedCLITerminalReaderCloseJoinsScanner(t *testing.T) {
	t.Parallel()

	source := newCloseUnblocksObservableReader()
	reader := newBufferedCLITerminalReader(source)
	select {
	case <-source.readStarted:
	case <-time.After(time.Second):
		t.Fatal("scanner did not begin reading")
	}
	closeDone := make(chan error, 1)
	go func() { closeDone <- reader.Close() }()
	select {
	case <-source.closeCalled:
	case <-time.After(time.Second):
		t.Fatal("reader Close did not close its source")
	}
	select {
	case <-closeDone:
		close(source.releaseRead)
		t.Fatal("reader Close returned before its scanner exited")
	default:
	}
	close(source.releaseRead)
	select {
	case err := <-closeDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("reader Close did not return after its scanner exited")
	}
}

func TestCLIRunUsesInjectedTerminalReader(t *testing.T) {
	bin := buildTestEcho(t)
	reader := newScriptedTerminalReader("hello")
	reader.addError(io.EOF)
	stdin := strings.NewReader("ignored")
	factoryCalls := 0
	cfg := runConfig{
		testEchoBin:     bin,
		stdinIsTerminal: func(io.Reader) bool { return true },
		newTerminalReader: func(got io.Reader) cliTerminalReader {
			factoryCalls++
			if got != stdin {
				t.Fatalf("terminal reader got %T, want supplied stdin", got)
			}
			return reader
		},
	}
	var stdout, stderr bytes.Buffer
	if code := runWithConfig([]string{"run", "--provider", "testecho"}, &stdout, &stderr, stdin, cfg); code != 0 {
		t.Fatalf("code = %d, stderr = %q", code, stderr.String())
	}
	if factoryCalls != 1 {
		t.Fatalf("terminal reader factory calls = %d, want 1", factoryCalls)
	}
	if stdout.String() != "echo: hello\n" || stderr.String() != "" {
		t.Fatalf("stdout = %q, stderr = %q", stdout.String(), stderr.String())
	}
}

func TestCLIAskNeverCreatesInteractiveTerminalReader(t *testing.T) {
	bin := buildTestEcho(t)
	cfg := runConfig{
		testEchoBin:     bin,
		stdinIsTerminal: func(io.Reader) bool { return true },
		newTerminalReader: func(io.Reader) cliTerminalReader {
			t.Fatal("ask created an interactive terminal reader")
			return nil
		},
	}
	var stdout, stderr bytes.Buffer
	if code := runWithConfig([]string{"ask", "--provider", "testecho", "hello"}, &stdout, &stderr, strings.NewReader(""), cfg); code != 0 {
		t.Fatalf("code = %d, stderr = %q", code, stderr.String())
	}
	if stdout.String() != "> hello\necho: hello\n" || stderr.String() != "" {
		t.Fatalf("stdout = %q, stderr = %q", stdout.String(), stderr.String())
	}
}

func permissionInteraction(id, allowID string) a3.InteractionEvent {
	return a3.InteractionEvent{
		ID: id, Provider: a3.Claude, Kind: a3.InteractionKindPermission,
		State: a3.InteractionStatePending, Title: "Run command", Message: "Run tests?",
		Context: a3.InteractionContext{Tool: "Bash", Command: "go test ./..."},
		Decisions: []a3.InteractionDecision{
			{ID: allowID, Label: "Allow once", Effect: a3.InteractionDecisionAllow, Scope: a3.InteractionDecisionOnce},
			{ID: "deny-id", Label: "Deny", Effect: a3.InteractionDecisionDeny, Scope: a3.InteractionDecisionOnce},
		},
	}
}

func equalInteractionAnswers(got, want []a3.InteractionAnswer) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i].QuestionID != want[i].QuestionID || strings.Join(got[i].Values, "\x00") != strings.Join(want[i].Values, "\x00") {
			return false
		}
	}
	return true
}

type scriptedTerminalResult struct {
	line string
	err  error
}

type closeUnblocksObservableReader struct {
	readStarted chan struct{}
	closeCalled chan struct{}
	closed      chan struct{}
	releaseRead chan struct{}
	readOnce    sync.Once
	closeOnce   sync.Once
}

func newCloseUnblocksObservableReader() *closeUnblocksObservableReader {
	return &closeUnblocksObservableReader{
		readStarted: make(chan struct{}), closeCalled: make(chan struct{}),
		closed: make(chan struct{}), releaseRead: make(chan struct{}),
	}
}

func (r *closeUnblocksObservableReader) Read([]byte) (int, error) {
	r.readOnce.Do(func() { close(r.readStarted) })
	<-r.closed
	<-r.releaseRead
	return 0, io.EOF
}

func (r *closeUnblocksObservableReader) Close() error {
	r.closeOnce.Do(func() {
		close(r.closed)
		close(r.closeCalled)
	})
	return nil
}

type stubbornTerminalReader struct {
	firstLine  string
	secondLine string

	firstStarted  chan struct{}
	firstCanceled chan struct{}
	releaseFirst  chan struct{}

	mu    sync.Mutex
	calls int
}

func newStubbornTerminalReader(first, second string) *stubbornTerminalReader {
	return &stubbornTerminalReader{
		firstLine: first, secondLine: second,
		firstStarted: make(chan struct{}), firstCanceled: make(chan struct{}), releaseFirst: make(chan struct{}),
	}
}

func (r *stubbornTerminalReader) ReadLine(ctx context.Context, _ bool) (string, error) {
	r.mu.Lock()
	call := r.calls
	r.calls++
	r.mu.Unlock()
	switch call {
	case 0:
		close(r.firstStarted)
		<-ctx.Done()
		close(r.firstCanceled)
		<-r.releaseFirst
		return r.firstLine, nil
	case 1:
		return r.secondLine, nil
	default:
		<-ctx.Done()
		return "", ctx.Err()
	}
}

func (r *stubbornTerminalReader) waitForFirstRead(t *testing.T) {
	t.Helper()
	select {
	case <-r.firstStarted:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for ordinary terminal read")
	}
}

func (r *stubbornTerminalReader) waitForFirstCancellation(t *testing.T) {
	t.Helper()
	select {
	case <-r.firstCanceled:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for interaction to cancel ordinary read")
	}
}

func (r *stubbornTerminalReader) releaseFirstRead() { close(r.releaseFirst) }

type scriptedTerminalReader struct {
	results chan scriptedTerminalResult
	started chan struct{}

	mu            sync.Mutex
	active        int
	maxActive     int
	secretReadCnt int
}

func newScriptedTerminalReader(lines ...string) *scriptedTerminalReader {
	r := &scriptedTerminalReader{
		results: make(chan scriptedTerminalResult, 32),
		started: make(chan struct{}, 32),
	}
	for _, line := range lines {
		r.addLine(line)
	}
	return r
}

func (r *scriptedTerminalReader) ReadLine(ctx context.Context, secret bool) (string, error) {
	r.mu.Lock()
	r.active++
	if r.active > r.maxActive {
		r.maxActive = r.active
	}
	if secret {
		r.secretReadCnt++
	}
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.active--
		r.mu.Unlock()
	}()

	select {
	case r.started <- struct{}{}:
	default:
	}
	select {
	case result := <-r.results:
		return result.line, result.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (r *scriptedTerminalReader) addLine(line string) {
	r.results <- scriptedTerminalResult{line: line}
}

func (r *scriptedTerminalReader) addError(err error) {
	r.results <- scriptedTerminalResult{err: err}
}

func (r *scriptedTerminalReader) waitForRead(t *testing.T) {
	t.Helper()
	select {
	case <-r.started:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for terminal read")
	}
}

func (r *scriptedTerminalReader) maxConcurrentReads() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.maxActive
}

func (r *scriptedTerminalReader) secretReads() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.secretReadCnt
}

type fakeCLIInputConversation struct {
	events chan a3.StreamEvent
	input  *recordingCLIInput

	mu             sync.Mutex
	received       []a3.InteractionResponse
	responseErrors []error
	response       chan a3.InteractionResponse
}

func newFakeCLIInputConversation() *fakeCLIInputConversation {
	return &fakeCLIInputConversation{
		events:   make(chan a3.StreamEvent, 16),
		input:    &recordingCLIInput{},
		response: make(chan a3.InteractionResponse, 16),
	}
}

func (r *fakeCLIInputConversation) Input() io.WriteCloser { return r.input }

func (r *fakeCLIInputConversation) Stream(context.Context) <-chan a3.StreamEvent { return r.events }

func (r *fakeCLIInputConversation) RespondInteraction(_ context.Context, response a3.InteractionResponse) error {
	r.mu.Lock()
	r.received = append(r.received, response)
	var err error
	if len(r.responseErrors) > 0 {
		err = r.responseErrors[0]
		r.responseErrors = r.responseErrors[1:]
	}
	r.mu.Unlock()
	r.response <- response
	return err
}

func (r *fakeCLIInputConversation) responses() []a3.InteractionResponse {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]a3.InteractionResponse(nil), r.received...)
}

func (r *fakeCLIInputConversation) onlyResponse(t *testing.T) a3.InteractionResponse {
	t.Helper()
	responses := r.responses()
	if len(responses) != 1 {
		t.Fatalf("responses = %#v, want one", responses)
	}
	return responses[0]
}

func (r *fakeCLIInputConversation) waitForResponse(t *testing.T) a3.InteractionResponse {
	t.Helper()
	select {
	case response := <-r.response:
		return response
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for interaction response")
		return a3.InteractionResponse{}
	}
}

type recordingCLIInput struct {
	mu       sync.Mutex
	buf      bytes.Buffer
	closed   bool
	closeErr error
}

func (w *recordingCLIInput) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return 0, errors.New("closed")
	}
	return w.buf.Write(p)
}

func (w *recordingCLIInput) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	return w.closeErr
}

func (w *recordingCLIInput) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

func (w *recordingCLIInput) Closed() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.closed
}

func waitCLIArbiter(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for input arbiter")
		return nil
	}
}

func waitForCLIInputClosed(t *testing.T, input *recordingCLIInput) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if input.Closed() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("timed out waiting for conversation input close")
}

func waitForCLIInput(t *testing.T, input *recordingCLIInput, want string) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if input.String() == want {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for conversation input %q; got %q", want, input.String())
}
