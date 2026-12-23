package acp

import (
	"fmt"
	"time"
)

// NoteProgress records agent progress (including out-of-band subagent updates)
// so an open session/prompt does not trip Config.PromptInactivityTimeout.
func (r *Runtime) NoteProgress() {
	r.mu.Lock()
	r.lastProgress = time.Now()
	r.mu.Unlock()
}

// startPromptInactivityWatch bounds how long an in-flight session/prompt may
// go without agent progress before failing the run. Pending permission or
// question prompts pause the timer. The returned function stops the watcher
// and waits for it to exit.
func (r *Runtime) startPromptInactivityWatch() func() {
	timeout := r.config.PromptInactivityTimeout
	if timeout <= 0 {
		return func() {}
	}
	r.NoteProgress()
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		for {
			select {
			case <-stop:
				return
			case <-r.ctx.Done():
				return
			case <-timer.C:
			}
			r.mu.Lock()
			if r.settled {
				r.mu.Unlock()
				return
			}
			now := time.Now()
			if len(r.permissions) > 0 || len(r.questions) > 0 {
				r.lastProgress = now
				r.mu.Unlock()
				timer.Reset(timeout)
				continue
			}
			remaining := timeout - now.Sub(r.lastProgress)
			r.mu.Unlock()
			if remaining > 0 {
				timer.Reset(remaining)
				continue
			}
			r.fail(fmt.Errorf("%s sent no updates for %s, so the turn was stopped; send a message to continue", r.config.Agent, formatInactivityDuration(timeout)))
			return
		}
	}()
	return func() {
		close(stop)
		<-done
	}
}

func formatInactivityDuration(d time.Duration) string {
	if d >= time.Minute && d%time.Minute == 0 {
		minutes := int(d / time.Minute)
		if minutes == 1 {
			return "1 minute"
		}
		return fmt.Sprintf("%d minutes", minutes)
	}
	return d.String()
}
