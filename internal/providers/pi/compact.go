package pi

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// Compact asks Pi to summarize the session, as /compact does in Pi's own
// interface. Pi answers when the summary is saved; the turn then ends.
func (p *Runtime) Compact(ctx context.Context, instructions string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return p.Start(TurnStart{Compact: true, CompactInstructions: instructions})
}

// compactRefused ends the turn with Pi's reason as the reply, such as
// "Nothing to compact (session too small)".
func (p *Runtime) compactRefused(reason string) {
	reason = strings.TrimSpace(stripVT(reason))
	if reason == "" {
		reason = "Pi gave no reason"
	}
	p.emitNotice("Pi did not compact the chat: " + reason + ".")
	p.compacted(nil)
}

// handleCompactionStart records an in-progress manual or auto compaction.
func (p *Runtime) handleCompactionStart(reason string) {
	p.mu.Lock()
	p.active = true
	p.compacting = true
	if p.wantEndEntries {
		p.readEntriesAtEnd = true
	}
	prevID := p.activeCompactionID
	p.compactionSeq++
	id := fmt.Sprintf("compaction-%d", p.compactionSeq)
	p.activeCompactionID = id
	p.mu.Unlock()

	if prevID != "" {
		p.emitCompaction(CompactionEvent{ID: prevID, Status: "cancelled"})
	}
	p.emitCompaction(CompactionEvent{ID: id, Status: "running", Reason: reason})
}

// handleCompactionEnd emits the terminal compaction state and only settles the
// turn when Pi is not about to retry after overflow compaction.
func (p *Runtime) handleCompactionEnd(raw []byte) {
	var event struct {
		Reason       string `json:"reason"`
		Aborted      bool   `json:"aborted"`
		WillRetry    bool   `json:"willRetry"`
		ErrorMessage string `json:"errorMessage"`
		Result       *struct {
			Summary              string `json:"summary"`
			TokensBefore         int    `json:"tokensBefore"`
			EstimatedTokensAfter int    `json:"estimatedTokensAfter"`
		} `json:"result"`
	}
	_ = json.Unmarshal(raw, &event)

	p.mu.Lock()
	id := p.activeCompactionID
	if id == "" {
		p.compactionSeq++
		id = fmt.Sprintf("compaction-%d", p.compactionSeq)
	}
	p.activeCompactionID = ""
	p.compacting = false
	if event.WillRetry {
		p.pendingAssistantErr = nil
	}
	if event.Result != nil && event.Result.EstimatedTokensAfter > 0 {
		p.contextUsage.Used = event.Result.EstimatedTokensAfter
		p.contextUsage.Input = event.Result.EstimatedTokensAfter
	}
	p.mu.Unlock()

	switch {
	case event.Result == nil && event.Aborted:
		p.emitCompaction(CompactionEvent{ID: id, Status: "cancelled", Reason: event.Reason})
	case event.Result == nil:
		errMsg := strings.TrimSpace(stripVT(event.ErrorMessage))
		if errMsg == "" {
			errMsg = "Pi context compaction failed."
		}
		p.emitCompaction(CompactionEvent{
			ID:     id,
			Status: "failed",
			Reason: event.Reason,
			Error:  boundString(errMsg, maxExtensionErrorBytes),
		})
	default:
		p.emitCompaction(CompactionEvent{
			ID:           id,
			Status:       "completed",
			Reason:       event.Reason,
			Summary:      boundString(strings.TrimSpace(stripVT(event.Result.Summary)), maxCompactionSummaryB),
			TokensBefore: event.Result.TokensBefore,
			TokensAfter:  event.Result.EstimatedTokensAfter,
		})
	}
	if !event.WillRetry {
		p.handleSettled()
	}
}

// compacted ends the turn of a compact command that Pi answered. The
// context the summary leaves is reported with the model's window when the
// session state arrives.
func (p *Runtime) compacted(data json.RawMessage) {
	var result struct {
		EstimatedTokensAfter int `json:"estimatedTokensAfter"`
	}
	_ = json.Unmarshal(data, &result)
	p.mu.Lock()
	if p.pendingPromptResponses > 0 {
		p.pendingPromptResponses--
	}
	p.settledWhilePromptPending = false
	p.active = false
	if result.EstimatedTokensAfter > 0 {
		p.contextUsage.Used = result.EstimatedTokensAfter
		p.contextUsage.Input = result.EstimatedTokensAfter
	}
	closing := p.closing
	p.mu.Unlock()
	if closing {
		if err := p.requestState(); err != nil {
			p.fail(fmt.Errorf("request pi rpc state: %w", err))
		}
	}
}
