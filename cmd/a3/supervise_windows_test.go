// Test overview:
//
// System under test: Windows stdin pipe shutdown handling for the transparent
// supervisor. These compile-targeted tests protect successful child status from
// benign ERROR_BROKEN_PIPE and ERROR_NO_DATA close races.

//go:build windows

package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"testing"

	"github.com/grafana/a3/pkg/a3"
	"golang.org/x/sys/windows"
)

func TestWindowsBenignInputClosePreservesSuccessfulChildStatus(t *testing.T) {
	tests := []struct {
		name string
		err  error
	}{
		{name: "broken pipe", err: windows.ERROR_BROKEN_PIPE},
		{name: "no data", err: windows.ERROR_NO_DATA},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler := newSuperviseHandler(io.Discard, io.Discard)
			handler.Finished(context.Background(), a3.Result{})
			t.Cleanup(handler.Cancel)
			inputErr := &os.PathError{Op: "close", Path: "|0", Err: tt.err}
			result := superviseResult{result: a3.Result{ExitCode: 0}}
			var stderr bytes.Buffer
			if got := finishSupervisedProcess(result, inputErr, handler, &stderr); got != 0 {
				t.Fatalf("exit code = %d, want child exit 0; stderr = %q", got, stderr.String())
			}
			if stderr.Len() != 0 {
				t.Fatalf("stderr = %q, want no benign-pipe diagnostic", stderr.String())
			}
		})
	}
}
