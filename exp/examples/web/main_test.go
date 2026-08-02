// Test overview:
//
// System under test: the experimental termview web example's index handler.
// This test verifies that response write failures are surfaced instead of silently ignored.

package main

import (
	"bytes"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestIndexReportsResponseWriteFailure(t *testing.T) {
	writeErr := errors.New("client disconnected")
	w := &failingResponseWriter{
		header: http.Header{},
		err:    writeErr,
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil)

	var logs bytes.Buffer
	originalOutput := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() {
		log.SetOutput(originalOutput)
	})

	(&server{}).index(w, r)

	if w.writes != 1 {
		t.Fatalf("writes = %d, want 1", w.writes)
	}
	if got := logs.String(); !strings.Contains(got, "write index response: client disconnected") {
		t.Fatalf("log = %q, want response write failure", got)
	}
}

type failingResponseWriter struct {
	header http.Header
	err    error
	writes int
}

func (w *failingResponseWriter) Header() http.Header {
	return w.header
}

func (w *failingResponseWriter) Write([]byte) (int, error) {
	w.writes++
	return 0, w.err
}

func (w *failingResponseWriter) WriteHeader(int) {}
