package pi

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const stopClearQueueTimeout = 400 * time.Millisecond

// Stop gracefully clears Pi's queued steers/follow-ups (reporting any dropped
// messages via SystemNotice) and sends abort before the process is terminated.
// The entire exchange — including stdin writes — is bounded by
// stopClearQueueTimeout so a hung Pi process with a full stdin pipe can never
// block process termination.
func (p *Runtime) Stop() error {
	p.mu.Lock()
	if p.failed != nil || p.stdinClosed || p.completed {
		p.mu.Unlock()
		return nil
	}
	clearID := p.nextRequestIDLocked()
	clearDone := make(chan struct{})
	p.clearQueueID = clearID
	p.clearQueueDone = clearDone
	p.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), stopClearQueueTimeout)
	defer cancel()

	exchangeDone := make(chan error, 1)
	go func() {
		clearCmd := struct {
			ID   string `json:"id"`
			Type string `json:"type"`
		}{ID: clearID, Type: "clear_queue"}
		if err := p.writeJSON(clearCmd); err == nil {
			select {
			case <-clearDone:
			case <-ctx.Done():
			}
		}
		p.mu.Lock()
		if p.clearQueueID == clearID {
			p.clearQueueID = ""
			p.clearQueueDone = nil
		}
		p.mu.Unlock()

		// If the stop budget already expired, return immediately so the worker
		// never blocks on a dead stdin pipe while the caller terminates Pi.
		if ctx.Err() != nil {
			exchangeDone <- nil
			return
		}
		// Send abort after clearing the queue so Pi does not immediately start
		// a queued message as abort lands. Ignore ErrInputClosed if stdin closed.
		err := p.Abort(ctx)
		if err == ErrInputClosed {
			err = nil
		}
		exchangeDone <- err
	}()

	select {
	case err := <-exchangeDone:
		return err
	case <-ctx.Done():
		p.mu.Lock()
		if p.clearQueueID == clearID {
			p.clearQueueID = ""
			p.clearQueueDone = nil
		}
		p.mu.Unlock()
		return nil
	}
}

func (p *Runtime) answerClearQueue(id string, success bool, data json.RawMessage) bool {
	p.mu.Lock()
	if id == "" || id != p.clearQueueID {
		p.mu.Unlock()
		return false
	}
	done := p.clearQueueDone
	p.clearQueueID = ""
	p.clearQueueDone = nil
	p.mu.Unlock()
	if done != nil {
		defer close(done)
	}
	if !success || len(data) == 0 {
		return true
	}
	var payload struct {
		Steering []string `json:"steering"`
		FollowUp []string `json:"followUp"`
	}
	if json.Unmarshal(data, &payload) != nil {
		return true
	}
	total := len(payload.Steering) + len(payload.FollowUp)
	if total == 0 {
		return true
	}
	var texts []string
	for _, s := range payload.Steering {
		if trimmed := stripVT(strings.TrimSpace(s)); trimmed != "" {
			texts = append(texts, trimmed)
		}
	}
	for _, s := range payload.FollowUp {
		if trimmed := stripVT(strings.TrimSpace(s)); trimmed != "" {
			texts = append(texts, trimmed)
		}
	}
	noun := "messages"
	if total == 1 {
		noun = "message"
	}
	title := fmt.Sprintf("Stop cleared %d queued %s Pi had not read", total, noun)
	body := boundString(strings.Join(texts, "\n\n"), maxClearedQueueNoticeB)
	p.emitSystemNotice(SystemNoticeEvent{
		ID:      p.nextNoticeID("queue-cleared"),
		Level:   "info",
		Title:   title,
		Message: body,
		Source:  "queue_cleared",
	})
	return true
}
