// Tests for the Grafana-local patch that runs Pi's RPC compact command.

package pi

import (
	"context"
	"strings"
	"testing"

	"github.com/grafana/a3/internal/providers"
)

func compactTurn(t *testing.T, instructions string) (*Runtime, *lineInput, *failures, *[]providers.ContextUsage, piCommand) {
	t.Helper()
	input := &lineInput{lines: make(chan string, 8)}
	failed := &failures{}
	usage := &[]providers.ContextUsage{}
	runtime := NewRuntime(input, RuntimeCallbacks{
		Error:        failed.add,
		ContextUsage: func(u providers.ContextUsage) { *usage = append(*usage, u) },
	})
	if err := runtime.Compact(context.Background(), instructions); err != nil {
		t.Fatalf("Compact() error = %v", err)
	}
	compact := input.next(t)
	if err := runtime.FinishInput(); err != nil {
		t.Fatalf("FinishInput() error = %v", err)
	}
	return runtime, input, failed, usage, compact
}

func TestCompactEndsTheTurnWithTheSummarysContext(t *testing.T) {
	for _, order := range []string{"answer first", "compaction_end first"} {
		t.Run(order, func(t *testing.T) {
			runtime, input, failed, usage, compact := compactTurn(t, "Keep the test names")
			if compact.Type != "compact" || compact.CustomInstructions != "Keep the test names" {
				t.Fatalf("command = %+v, want compact with the instructions", compact)
			}
			answer := `{"type":"response","id":"` + compact.ID + `","command":"compact","success":true,"data":{"summary":"s","tokensBefore":150000,"estimatedTokensAfter":32000}}`
			if order == "compaction_end first" {
				runtime.HandleLine(`{"type":"compaction_end","reason":"manual"}`)
			}
			runtime.HandleLine(answer)
			state := input.next(t)
			if state.Type != "get_state" {
				t.Fatalf("command = %+v, want get_state", state)
			}
			runtime.HandleLine(`{"type":"response","id":"` + state.ID + `","command":"get_state","success":true,"data":{"sessionId":"s1","model":{"contextWindow":200000}}}`)
			if !runtime.Completed() {
				t.Fatal("the compaction did not end the turn")
			}
			if errs := failed.list(); len(errs) != 0 {
				t.Fatalf("the turn failed: %v", errs)
			}
			if len(*usage) != 1 || (*usage)[0].Used != 32000 || (*usage)[0].Limit != 200000 {
				t.Fatalf("usage = %+v, want 32000 of 200000", *usage)
			}
		})
	}
}

func TestCompactWithoutInstructionsSendsNone(t *testing.T) {
	_, _, _, _, compact := compactTurn(t, "")
	if compact.Type != "compact" || compact.CustomInstructions != "" {
		t.Fatalf("command = %+v, want a bare compact", compact)
	}
}

// Pi refuses to compact a short session: the reply gives the reason, and the
// turn ends without an error.
func TestARefusedCompactRepliesWithPisReason(t *testing.T) {
	input := &lineInput{lines: make(chan string, 8)}
	failed := &failures{}
	var text strings.Builder
	runtime := NewRuntime(input, RuntimeCallbacks{Error: failed.add, Notice: func(s string) { text.WriteString(s) }})
	if err := runtime.Compact(context.Background(), ""); err != nil {
		t.Fatalf("Compact() error = %v", err)
	}
	compact := input.next(t)
	if err := runtime.FinishInput(); err != nil {
		t.Fatalf("FinishInput() error = %v", err)
	}
	runtime.HandleLine(`{"type":"response","id":"` + compact.ID + `","command":"compact","success":false,"error":"Nothing to compact (session too small)"}`)
	state := input.next(t)
	runtime.HandleLine(`{"type":"response","id":"` + state.ID + `","command":"get_state","success":true,"data":{"sessionId":"s1"}}`)
	if !runtime.Completed() || len(failed.list()) != 0 {
		t.Fatalf("completed=%v errors=%v, want a finished turn", runtime.Completed(), failed.list())
	}
	if got := text.String(); got != "Pi did not compact the chat: Nothing to compact (session too small)." {
		t.Fatalf("reply = %q", got)
	}
}
