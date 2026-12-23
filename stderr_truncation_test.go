package a3

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestStderrTruncationInFinalResults(t *testing.T) {
	half := maxCapturedStderrBytes / 2
	exact := strings.Repeat("x", maxCapturedStderrBytes-1)
	tests := []struct {
		name      string
		lines     []string
		truncated bool
	}{
		{name: "empty"},
		{name: "below", lines: []string{"complete diagnostic"}},
		{name: "exact single", lines: []string{exact}},
		{name: "over single", lines: []string{"!" + exact}, truncated: true},
		{name: "exact repeated", lines: []string{strings.Repeat("a", half-1), strings.Repeat("b", half-1)}},
		{name: "over repeated", lines: []string{"!", strings.Repeat("a", half-1), strings.Repeat("b", half-1)}, truncated: true},
		{name: "exact replaces prior", lines: []string{"omitted", exact}, truncated: true},
		{name: "large replaces prior", lines: []string{"omitted", "!" + exact}, truncated: true},
		{name: "stays truncated after more writes", lines: []string{"!" + exact, "last diagnostic"}, truncated: true},
	}
	for _, method := range []string{"Ask", "Wait"} {
		for _, test := range tests {
			t.Run(method+"/"+test.name, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				runner := newFakeRunner()
				hooks := &recordingConversationHooks{}
				client := New(withProcessRunner(runner), WithHook(hooks.Hook))
				t.Cleanup(func() {
					if err := client.Close(); err != nil {
						t.Error(err)
					}
				})
				type outcome struct {
					result Result
					err    error
				}
				done := make(chan outcome, 1)
				var conversation *Conversation
				if method == "Ask" {
					go func() { result, err := client.Ask(ctx, Request{Provider: TestEcho}); done <- outcome{result, err} }()
				} else {
					var err error
					conversation, err = client.Start(ctx, Request{Provider: TestEcho})
					if err != nil {
						t.Fatal(err)
					}
					go func() { result, err := conversation.Wait(ctx); done <- outcome{result, err} }()
				}
				process := runner.waitForProcess(t)
				process.stdout.WriteString("ordinary stdout\n")
				var all strings.Builder
				for _, line := range test.lines {
					process.stderr.WriteString(line + "\n")
					all.WriteString(line + "\n")
				}
				process.finish(nil)
				finished := <-done
				if finished.err != nil {
					t.Fatal(finished.err)
				}
				result := finished.result
				want := all.String()
				if len(want) > maxCapturedStderrBytes {
					want = want[len(want)-maxCapturedStderrBytes:]
				}
				if result.Stderr != want {
					t.Errorf("retained stderr differs: got %d bytes, want exact %d-byte tail", len(result.Stderr), len(want))
				}
				if result.StderrTruncated != test.truncated {
					t.Errorf("StderrTruncated = %v, want %v (input %d bytes, retained %d)", result.StderrTruncated, test.truncated, all.Len(), len(result.Stderr))
				}
				if result.Output != "ordinary stdout\n" || !result.ExitOK || result.ExitCode != 0 {
					t.Errorf("normal output/status changed: output=%q exit=%d ok=%v", result.Output, result.ExitCode, result.ExitOK)
				}
				snapshots := hooks.finishesSnapshot()
				if len(snapshots) != 1 || !reflect.DeepEqual(snapshots[0], result) {
					t.Error("finished hook snapshot differs from final result")
				}
				encoded, err := json.Marshal(result)
				if err != nil {
					t.Fatal(err)
				}
				var decoded Result
				if err := json.Unmarshal(encoded, &decoded); err != nil {
					t.Fatal(err)
				}
				if decoded.StderrTruncated != test.truncated || decoded.Stderr != want {
					t.Error("JSON result snapshot lost stderr or truncation flag")
				}
				if conversation != nil {
					// A caller's copy cannot change future Wait results after buffer release.
					finished.result.StderrTruncated = !test.truncated
					again, err := conversation.Wait(ctx)
					if err != nil {
						t.Fatal(err)
					}
					if !reflect.DeepEqual(again, result) {
						t.Error("repeated Wait lost or mutated settled result")
					}
				}
			})
		}
	}
}
