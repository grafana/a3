// Test overview:
//
// System under test: Client and Process lifecycle behavior using an in-memory fake process runner.
// These tests exercise ask delegation, stdin handling, cancellation, concurrent process isolation, and default workdirs.
// The suite protects core orchestration behavior without depending on real provider binaries.

package a3

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/grafana/a3/pkg/proc"
)

func newTestClient(opts ...Option) (*Client, func() error) {
	client := New(opts...)
	return client, client.Close
}

func TestClientLifecycleWithFakeRunner(t *testing.T) {
	t.Parallel()
	fake := newFakeRunner()
	c, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	run, err := c.Start(context.Background(), Request{Provider: TestEcho})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	if run.ID() == "" {
		t.Fatal("empty process id")
	}
	if !strings.HasPrefix(run.ID(), "a3-conversation-") {
		t.Fatalf("process id = %q, want a3-conversation- prefix", run.ID())
	}
	if _, err := io.WriteString(run.Input(), "hello"); err != nil {
		t.Fatal(err)
	}
	if err := run.Input().Close(); err != nil {
		t.Fatal(err)
	}
	subprocess.stdout.WriteString("out\n")
	subprocess.stderr.WriteString("err\n")
	subprocess.finish(nil)
	result, err := run.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Output != "out\n" || result.Stderr != "err\n" || result.ExitCode != 0 {
		t.Fatalf("unexpected result: %#v", result)
	}
	if result.ID != run.ID() {
		t.Fatalf("result ID = %q, want %q", result.ID, run.ID())
	}
	if got := subprocess.stdin.String(); got != "hello\n" {
		t.Fatalf("stdin = %q", got)
	}
}

func TestProcessInputControlsInputClosure(t *testing.T) {
	t.Parallel()
	fake := newFakeRunner()
	c, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	run, err := c.Start(context.Background(), Request{Provider: TestEcho})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)

	input := run.Input()
	if _, err := io.WriteString(input, "first"); err != nil {
		t.Fatal(err)
	}
	if subprocess.stdin.Closed() {
		t.Fatal("stdin closed after input Write")
	}

	if _, err := io.WriteString(input, "second"); err != nil {
		t.Fatal(err)
	}
	if err := input.Close(); err != nil {
		t.Fatal(err)
	}
	if !subprocess.stdin.Closed() {
		t.Fatal("stdin remains open after final message")
	}
	if err := input.Close(); err != nil {
		t.Fatalf("second input Close error = %v", err)
	}
	if _, err := io.WriteString(input, "third"); err == nil || err.Error() != "process input is closed" {
		t.Fatalf("input Write after Close error = %v, want process input is closed", err)
	}
	if got := subprocess.stdin.String(); got != "first\nsecond\n" {
		t.Fatalf("stdin = %q", got)
	}
	subprocess.finish(nil)
	if _, err := run.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestProcessWaitClosesUnrequestedInput(t *testing.T) {
	t.Parallel()
	fake := newFakeRunner()
	c, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	run, err := c.Start(context.Background(), Request{Provider: TestEcho})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)

	waitDone := make(chan error, 1)
	go func() {
		_, err := run.Wait(context.Background())
		waitDone <- err
	}()

	deadline := time.After(time.Second)
	closed := false
waitForClose:
	for !closed {
		closed = subprocess.stdin.Closed()
		if closed {
			break
		}
		select {
		case <-deadline:
			break waitForClose
		case <-time.After(time.Millisecond):
		}
	}
	if !closed {
		subprocess.finish(nil)
		<-waitDone
		t.Fatal("stdin remains open after Wait without Input")
	}
	if _, err := io.WriteString(run.Input(), "too late"); err == nil || err.Error() != "process input is closed" {
		t.Fatalf("Input after Wait Write error = %v, want process input is closed", err)
	}

	subprocess.finish(nil)
	if err := <-waitDone; err != nil {
		t.Fatal(err)
	}
}

func TestProcessWaitIgnoresAlreadyClosedUnrequestedInput(t *testing.T) {
	t.Parallel()
	fake := newFakeRunner()
	c, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	run, err := c.Start(context.Background(), Request{Provider: TestEcho})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	subprocess.stdin.closeErr = os.ErrClosed

	waitDone := make(chan error, 1)
	go func() {
		_, err := run.Wait(context.Background())
		waitDone <- err
	}()
	waitForClosedStdin(t, subprocess.stdin)
	subprocess.finish(nil)
	if err := <-waitDone; err != nil {
		t.Fatalf("Wait error = %v, want nil", err)
	}
}

func TestProcessWaitLeavesRequestedInputOpen(t *testing.T) {
	t.Parallel()
	fake := newFakeRunner()
	c, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	run, err := c.Start(context.Background(), Request{Provider: TestEcho})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	input := run.Input()

	waitDone := make(chan error, 1)
	go func() {
		_, err := run.Wait(context.Background())
		waitDone <- err
	}()

	select {
	case err := <-waitDone:
		t.Fatalf("Wait returned before process finished: %v", err)
	case <-time.After(10 * time.Millisecond):
	}
	if subprocess.stdin.Closed() {
		t.Fatal("stdin closed after Wait when Input was requested")
	}
	if err := input.Close(); err != nil {
		t.Fatal(err)
	}
	subprocess.finish(nil)
	if err := <-waitDone; err != nil {
		t.Fatal(err)
	}
}

func TestProcessDoesNotExposeRemovedInputMethods(t *testing.T) {
	t.Parallel()
	if _, ok := reflect.TypeOf(&Conversation{}).MethodByName("CloseInput"); ok {
		t.Fatal("Process exposes CloseInput; use Input().Close instead")
	}
	if _, ok := reflect.TypeOf(&Conversation{}).MethodByName("SendAndClose"); ok {
		t.Fatal("Process exposes SendAndClose; use Input().Write and Input().Close instead")
	}
	if _, ok := reflect.TypeOf(&Conversation{}).MethodByName("Close"); ok {
		t.Fatal("Process exposes Close; use Input().Close instead")
	}
	if _, ok := reflect.TypeOf(&Conversation{}).MethodByName("SendPartial"); ok {
		t.Fatal("Process exposes SendPartial; use Input().Write instead")
	}
	if _, ok := reflect.TypeOf(&Conversation{}).MethodByName("Send"); ok {
		t.Fatal("Process exposes Send; use Input().Write and Input().Close instead")
	}
	if _, ok := reflect.TypeOf(&Conversation{}).MethodByName("Input"); !ok {
		t.Fatal("Process does not expose Input")
	}
}

func TestProcessDoesNotExposeRawEvents(t *testing.T) {
	t.Parallel()
	if _, ok := reflect.TypeOf(&Conversation{}).MethodByName("Events"); ok {
		t.Fatal("Conversation exposes Events; use Stream or Hook instead")
	}
}

func TestClientAskDelegatesToProcessLifecycle(t *testing.T) {
	t.Parallel()
	fake := newFakeRunner()
	c, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	started := make(chan *fakeProcess, 1)
	go func() {
		p := fake.waitForProcess(t)
		started <- p
		waitForStdin(t, p.stdin, "question\n", true)
		p.stdout.WriteString("answer\n")
		p.finish(nil)
	}()
	result, err := c.Ask(context.Background(), Request{Provider: TestEcho, Prompt: "question"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Output != "answer\n" {
		t.Fatalf("output = %q", result.Output)
	}
	subprocess := <-started
	if got := subprocess.stdin.String(); got != "question\n" {
		t.Fatalf("stdin = %q", got)
	}
	if !subprocess.stdin.Closed() {
		t.Fatal("stdin was not closed")
	}
}

func TestClientAskCompletesManagedClaudeInput(t *testing.T) {
	t.Parallel()
	fake := newFakeRunner()
	c, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	started := make(chan *fakeProcess, 1)
	go func() {
		p := fake.waitForProcess(t)
		started <- p
		commands := waitForRPCCommands(t, p.stdin, 1)
		initializeID, _ := commands[0]["request_id"].(string)
		p.stdout.WriteString(`{"type":"control_response","response":{"subtype":"success","request_id":"` + initializeID + `","response":{}}}` + "\n")
		waitForRPCCommands(t, p.stdin, 2)
		p.stdout.WriteString(`{"type":"result","subtype":"success","session_id":"claude-session","is_error":false,"result":"answer"}` + "\n")
		waitForClosedStdin(t, p.stdin)
		p.finish(nil)
	}()
	result, err := c.Ask(context.Background(), Request{Provider: Claude, Prompt: "question"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Output != "" || result.Message != "answer" {
		t.Fatalf("result = %#v, want normalized answer without native output", result)
	}
	subprocess := <-started
	commands := decodeJSONLines(t, subprocess.stdin.String())
	if len(commands) != 2 {
		t.Fatalf("stdin = %q, want initialize and user records", subprocess.stdin.String())
	}
	message, _ := commands[1]["message"].(map[string]any)
	if got := message["content"]; got != "question" {
		t.Fatalf("Claude prompt = %#v, want question", got)
	}
	if !subprocess.stdin.Closed() {
		t.Fatal("stdin was not closed")
	}
}

func TestProcessCancellationAndSignals(t *testing.T) {
	t.Parallel()
	fake := newFakeRunner()
	c, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	run, err := c.Start(context.Background(), Request{Provider: TestEcho})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	<-run.ready
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	if _, err := run.Wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Wait error = %v, want deadline", err)
	}
	go func() {
		time.Sleep(5 * time.Millisecond)
		subprocess.finish(nil)
	}()
	if err := run.Stop(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	subprocess.waitForSignal(t, syscall.SIGTERM)
}

func TestConcurrentRunsAreIndependent(t *testing.T) {
	t.Parallel()
	fake := newFakeRunner()
	c, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	run1, err := c.Start(context.Background(), Request{Provider: TestEcho})
	if err != nil {
		t.Fatal(err)
	}
	p1 := fake.waitForProcess(t)
	run2, err := c.Start(context.Background(), Request{Provider: TestEcho})
	if err != nil {
		t.Fatal(err)
	}
	p2 := fake.waitForProcess(t)
	p2.stdout.WriteString("two\n")
	p2.finish(nil)
	p1.stdout.WriteString("one\n")
	p1.finish(nil)
	r2, err := run2.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	r1, err := run1.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if r1.Output != "one\n" || r2.Output != "two\n" {
		t.Fatalf("outputs = %q %q", r1.Output, r2.Output)
	}
}

func TestClientStartDefaultsWorkdirToCurrentDirectory(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)

	fake := newFakeRunner()
	c, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()

	run, err := c.Start(context.Background(), Request{Provider: TestEcho})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	<-run.ready
	if subprocess.spec.Workdir != cwd {
		t.Fatalf("Workdir = %q, want %q", subprocess.spec.Workdir, cwd)
	}

	subprocess.finish(nil)
	if _, err := run.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestPiRPCProcessLifecycle(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation := Continuation("old-pi-session")
	run, err := client.Start(context.Background(), Request{
		Provider:     Pi,
		Prompt:       "first prompt",
		Continuation: conversation,
	})
	if err != nil {
		t.Fatal(err)
	}
	process := fake.waitForProcess(t)
	commands := waitForRPCCommands(t, process.stdin, 1)
	if commands[0]["type"] != "prompt" || commands[0]["message"] != "first prompt" {
		t.Fatalf("initial command = %#v", commands[0])
	}
	firstID, _ := commands[0]["id"].(string)
	process.stdout.WriteString(`{"id":"` + firstID + `","type":"response","command":"prompt","success":true}` + "\n")

	input := run.Input()
	if _, err := io.WriteString(input, "change direction"); err != nil {
		t.Fatal(err)
	}
	commands = waitForRPCCommands(t, process.stdin, 2)
	if commands[1]["message"] != "change direction" || commands[1]["streamingBehavior"] != "steer" {
		t.Fatalf("steering command = %#v", commands[1])
	}
	secondID, _ := commands[1]["id"].(string)
	process.stdout.WriteString(`{"id":"` + secondID + `","type":"response","command":"prompt","success":true}` + "\n")
	if process.stdin.Closed() {
		t.Fatal("stdin closed before settlement")
	}
	if err := input.Close(); err != nil {
		t.Fatal(err)
	}

	process.stdout.WriteString("{\"type\":\"message_end\",\"message\":{\"role\":\"assistant\",\"content\":[{\"type\":\"text\",\"text\":\"completed\"}]}}\n")
	process.stdout.WriteString("{\"type\":\"agent_settled\"}\n")
	commands = waitForRPCCommands(t, process.stdin, 3)
	stateID, _ := commands[2]["id"].(string)
	process.stdout.WriteString(`{"id":"` + stateID + `","type":"response","command":"get_state","success":true,"data":{"sessionId":"pi-session"}}` + "\n")
	waitForClosedStdin(t, process.stdin)
	process.finish(nil)

	result, err := run.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.Output, `"type":"message_end"`) {
		t.Fatalf("raw output = %q, want message_end JSONL", result.Output)
	}
	if result.Message != "completed" {
		t.Fatalf("message = %q, want completed", result.Message)
	}
	if result.Continuation != "pi-session" {
		t.Fatalf("continuation = %q, want pi-session", result.Continuation)
	}
}

func TestProcessIgnoresEventsAfterEventStreamCloses(t *testing.T) {
	t.Parallel()

	run := &Conversation{events: make(chan Event, 1)}
	run.closeEvents()
	run.emit(Event{Type: EventStderr, Data: "late write failure"})
	if run.stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want late event ignored", run.stderr.String())
	}
}

func TestPiRPCUnexpectedCleanExitFailsRun(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	run, err := client.Start(context.Background(), Request{Provider: Pi, Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	process := fake.waitForProcess(t)
	waitForRPCCommands(t, process.stdin, 1)
	process.finish(nil)

	_, err = run.Wait(context.Background())
	if err == nil || !strings.Contains(err.Error(), "unexpected pi rpc EOF") {
		t.Fatalf("error = %v, want unexpected Pi RPC EOF", err)
	}
}

func TestPiRPCUnexpectedProcessFailureTerminalizesTransport(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	run, err := client.Start(context.Background(), Request{Provider: Pi, Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	process := fake.waitForProcess(t)
	waitForRPCCommands(t, process.stdin, 1)
	process.finish(errors.New("pi crashed"))

	result, err := run.Wait(context.Background())
	if err == nil || !strings.Contains(err.Error(), "pi crashed") || !strings.Contains(err.Error(), "unexpected pi rpc EOF") {
		t.Fatalf("error = %v, want process and protocol failures", err)
	}
	if !strings.Contains(result.Stderr, "unexpected pi rpc EOF") {
		t.Fatalf("stderr = %q", result.Stderr)
	}
	if _, err := io.WriteString(run.Input(), "too late"); err == nil {
		t.Fatal("input Write succeeded after failed run")
	}
}

func TestPiRPCProtocolErrorFailsRun(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	run, err := client.Start(context.Background(), Request{Provider: Pi, Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	process := fake.waitForProcess(t)
	waitForRPCCommands(t, process.stdin, 1)
	process.stdout.WriteString("not-json\n")
	waitForClosedStdin(t, process.stdin)
	process.finish(nil)

	result, err := run.Wait(context.Background())
	if err == nil || !strings.Contains(err.Error(), "decode pi rpc line") {
		t.Fatalf("error = %v", err)
	}
	if !strings.Contains(result.Stderr, "decode pi rpc line") {
		t.Fatalf("stderr = %q", result.Stderr)
	}
}

func waitForRPCCommands(t *testing.T, stdin *recordingWriteCloser, count int) []map[string]any {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		text := stdin.String()
		if strings.Count(text, "\n") >= count {
			return decodeJSONLines(t, text)
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d RPC commands; stdin = %q", count, stdin.String())
	return nil
}

func initializeClaudeProcess(t *testing.T, process *fakeProcess) []map[string]any {
	t.Helper()
	commands := waitForRPCCommands(t, process.stdin, 1)
	initializeID, _ := commands[0]["request_id"].(string)
	if initializeID == "" {
		t.Fatalf("Claude initialize request = %#v, want private request ID", commands[0])
	}
	process.stdout.WriteString(`{"type":"control_response","response":{"subtype":"success","request_id":"` + initializeID + `","response":{}}}` + "\n")
	return waitForRPCCommands(t, process.stdin, 2)
}

func claudeUserContent(command map[string]any) string {
	message, _ := command["message"].(map[string]any)
	content, _ := message["content"].(string)
	return content
}

func waitForClosedStdin(t *testing.T, stdin *recordingWriteCloser) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if stdin.Closed() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("timed out waiting for stdin close")
}

func waitForStdin(t *testing.T, stdin *recordingWriteCloser, want string, wantClosed bool) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if stdin.String() == want && stdin.Closed() == wantClosed {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for stdin = %q, closed = %t; got %q, closed = %t", want, wantClosed, stdin.String(), stdin.Closed())
}

func hasLog(logs map[string]string, stream, data string) bool {
	for name, got := range logs {
		if strings.Contains(name, stream) && got == data {
			return true
		}
	}
	return false
}

type fakeRunner struct {
	mu       sync.Mutex
	next     int
	failNext int
	started  chan *fakeProcess
}

func newFakeRunner() *fakeRunner {
	return &fakeRunner{started: make(chan *fakeProcess, 16)}
}

func (r *fakeRunner) StartProcess(_ context.Context, spec CommandSpec) (proc.Process, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failNext > 0 {
		r.failNext--
		return nil, errors.New("fake start failure")
	}
	r.next++
	p := &fakeProcess{
		pid:    1000 + r.next,
		pgid:   2000 + r.next,
		stdin:  &recordingWriteCloser{},
		stdout: newBlockingBuffer(),
		stderr: newBlockingBuffer(),
		done:   make(chan error, 1),
		sigCh:  make(chan syscall.Signal, 1),
		killCh: make(chan struct{}, 1),
		spec:   spec,
	}
	r.started <- p
	return p, nil
}

func (r *fakeRunner) waitForProcess(t *testing.T) *fakeProcess {
	t.Helper()
	select {
	case p := <-r.started:
		return p
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for process")
	}
	return nil
}

func (r *fakeRunner) processCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.next
}

type fakeProcess struct {
	pid    int
	pgid   int
	stdin  *recordingWriteCloser
	stdout *blockingBuffer
	stderr *blockingBuffer
	done   chan error
	sigCh  chan syscall.Signal
	killCh chan struct{}
	spec   CommandSpec
	killed bool
}

func (p *fakeProcess) PID() int              { return p.pid }
func (p *fakeProcess) PGID() int             { return p.pgid }
func (p *fakeProcess) Stdin() io.WriteCloser { return p.stdin }
func (p *fakeProcess) Stdout() io.Reader     { return p.stdout }
func (p *fakeProcess) Stderr() io.Reader     { return p.stderr }
func (p *fakeProcess) Wait() error           { return <-p.done }
func (p *fakeProcess) Signal(sig os.Signal) error {
	signal := sig.(syscall.Signal)
	select {
	case p.sigCh <- signal:
	default:
	}
	return nil
}
func (p *fakeProcess) Kill() error {
	p.killed = true
	select {
	case p.killCh <- struct{}{}:
	default:
	}
	return nil
}
func (p *fakeProcess) finish(err error) {
	p.stdout.Close()
	p.stderr.Close()
	p.done <- err
}

func (p *fakeProcess) waitForSignal(t *testing.T, want syscall.Signal) {
	t.Helper()
	select {
	case got := <-p.sigCh:
		if got != want {
			t.Fatalf("signal = %v, want %v", got, want)
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for signal %v", want)
	}
}

type blockingBuffer struct {
	mu     sync.Mutex
	cond   *sync.Cond
	buf    bytes.Buffer
	closed bool
}

func newBlockingBuffer() *blockingBuffer {
	b := &blockingBuffer{}
	b.cond = sync.NewCond(&b.mu)
	return b
}

func (b *blockingBuffer) WriteString(s string) {
	b.mu.Lock()
	_, _ = b.buf.WriteString(s)
	b.cond.Broadcast()
	b.mu.Unlock()
}

func (b *blockingBuffer) Read(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for b.buf.Len() == 0 && !b.closed {
		b.cond.Wait()
	}
	if b.buf.Len() == 0 && b.closed {
		return 0, io.EOF
	}
	return b.buf.Read(p)
}

func (b *blockingBuffer) Close() {
	b.mu.Lock()
	b.closed = true
	b.cond.Broadcast()
	b.mu.Unlock()
}
