// Test overview:
//
// System under test: bounded output delivery for the transparent command
// supervisor. These tests cover exact ordered short writes, stream-local write
// failures, cancellation under backpressure, and lock-free error inspection.

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/grafana/a3/pkg/a3"
)

func TestSuperviseHandlerPreservesPartialWritesOnBothStreams(t *testing.T) {
	stdout := &shortWriter{max: 3}
	stderr := &shortWriter{max: 2}
	handler := newSuperviseHandler(stdout, stderr)
	t.Cleanup(handler.Cancel)

	handler.Event(context.Background(), a3.Event{Type: a3.EventStdout, Data: "stdout-"})
	handler.Event(context.Background(), a3.Event{Type: a3.EventStdout, Data: "payload"})
	handler.Event(context.Background(), a3.Event{Type: a3.EventStderr, Data: "stderr-"})
	handler.Event(context.Background(), a3.Event{Type: a3.EventStderr, Data: "payload"})
	handler.Finished(context.Background(), a3.Result{})
	handler.Wait()

	if got, want := stdout.String(), "stdout-payload"; got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
	if got, want := stderr.String(), "stderr-payload"; got != want {
		t.Fatalf("stderr = %q, want %q", got, want)
	}
	if err := handler.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestSuperviseHandlerReportsPartialWriteErrorsWithoutStallingOtherStream(t *testing.T) {
	for _, failedStream := range []string{"stdout", "stderr"} {
		t.Run(failedStream, func(t *testing.T) {
			wantErr := errors.New(failedStream + " failed")
			failed := &failAfterWriter{remaining: 5, err: wantErr}
			healthy := &shortWriter{max: 1}
			var stdout, stderr io.Writer = failed, healthy
			if failedStream == "stderr" {
				stdout, stderr = healthy, failed
			}
			handler := newSuperviseHandler(stdout, stderr)
			t.Cleanup(handler.Cancel)

			handler.Event(context.Background(), a3.Event{Type: a3.EventStdout, Data: "stdout-payload"})
			handler.Event(context.Background(), a3.Event{Type: a3.EventStderr, Data: "stderr-payload"})
			handler.Finished(context.Background(), a3.Result{})
			handler.Wait()

			if got, want := failed.String(), failedStream[:5]; got != want {
				t.Fatalf("partial %s = %q, want %q", failedStream, got, want)
			}
			healthyWant := "stderr-payload"
			if failedStream == "stderr" {
				healthyWant = "stdout-payload"
			}
			if got := healthy.String(); got != healthyWant {
				t.Fatalf("healthy stream = %q, want %q", got, healthyWant)
			}
			if err := handler.Err(); !errors.Is(err, wantErr) {
				t.Fatalf("handler error = %v, want %v", err, wantErr)
			}
		})
	}
}

func TestSuperviseHandlerCancellationReleasesBackpressure(t *testing.T) {
	blocked := newBlockingWriter()
	defer blocked.Release()
	handler := newSuperviseHandler(blocked, io.Discard)
	t.Cleanup(handler.Cancel)

	handler.Event(context.Background(), a3.Event{Type: a3.EventStdout, Data: "first"})
	select {
	case <-blocked.started:
	case <-time.After(time.Second):
		t.Fatal("output writer did not block")
	}
	handler.Event(context.Background(), a3.Event{Type: a3.EventStdout, Data: "queued"})
	eventDone := make(chan struct{})
	go func() {
		handler.Event(context.Background(), a3.Event{Type: a3.EventStdout, Data: "backpressured"})
		close(eventDone)
	}()

	select {
	case <-eventDone:
		t.Fatal("third event passed a saturated one-item queue")
	case <-time.After(25 * time.Millisecond):
	}
	errDone := make(chan error, 1)
	go func() { errDone <- handler.Err() }()
	select {
	case err := <-errDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("Err blocked behind an output write")
	}

	handler.Cancel()
	handler.Wait()
	select {
	case <-eventDone:
	case <-time.After(time.Second):
		t.Fatal("cancel did not release backpressured event delivery")
	}
}

func TestSuperviseHandlerDrainDeadlineCancelsBlockedFinalOutput(t *testing.T) {
	blocked := newBlockingWriter()
	defer blocked.Release()
	handler := newSuperviseHandler(blocked, io.Discard)
	t.Cleanup(handler.Cancel)

	handler.Event(context.Background(), a3.Event{Type: a3.EventStdout, Data: "final output"})
	select {
	case <-blocked.started:
	case <-time.After(time.Second):
		t.Fatal("output writer did not block")
	}
	handler.Finished(context.Background(), a3.Result{})
	deadline := make(chan time.Time, 1)
	deadline <- time.Now()

	drained := make(chan struct{})
	go func() {
		handler.DrainUntil(nil, nil, deadline)
		close(drained)
	}()
	select {
	case <-drained:
	case <-time.After(time.Second):
		t.Fatal("final output drain did not honor its deadline")
	}
	handler.Wait()
}

func TestFinishSupervisedProcessSkipsBlockedDiagnosticsAfterCancellation(t *testing.T) {
	blocked := newBlockingWriter()
	defer blocked.Release()
	handler := newSuperviseHandler(io.Discard, io.Discard)
	handler.Cancel()
	result := superviseResult{
		result: a3.Result{ExitCode: -1},
		err:    errors.New("forced stop failed"),
	}

	done := make(chan int, 1)
	go func() {
		done <- finishSupervisedProcess(result, nil, handler, blocked)
	}()
	select {
	case code := <-done:
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
	case <-time.After(time.Second):
		t.Fatal("post-cancel diagnostic blocked supervisor exit")
	}
}

type shortWriter struct {
	buf bytes.Buffer
	max int
}

func (w *shortWriter) Write(p []byte) (int, error) {
	if len(p) > w.max {
		p = p[:w.max]
	}
	return w.buf.Write(p)
}

func (w *shortWriter) String() string { return w.buf.String() }

type failAfterWriter struct {
	buf       bytes.Buffer
	remaining int
	err       error
}

func (w *failAfterWriter) Write(p []byte) (int, error) {
	if w.remaining <= 0 {
		return 0, w.err
	}
	if len(p) > w.remaining {
		p = p[:w.remaining]
	}
	n, _ := w.buf.Write(p)
	w.remaining -= n
	if w.remaining == 0 {
		return n, w.err
	}
	return n, nil
}

func (w *failAfterWriter) String() string { return w.buf.String() }

type blockingWriter struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func newBlockingWriter() *blockingWriter {
	return &blockingWriter{started: make(chan struct{}), release: make(chan struct{})}
}

func (w *blockingWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.started) })
	<-w.release
	return len(p), nil
}

func (w *blockingWriter) Release() {
	select {
	case <-w.release:
	default:
		close(w.release)
	}
}
