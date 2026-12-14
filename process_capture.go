package a3

import (
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/grafana/a3/pkg/proc"
)

// captureReader spends its post-exit grace period waiting for pipe reads.
// Time spent delivering buffered lines to the provider is outside that budget.
type captureReader struct {
	source    io.Reader
	exited    <-chan struct{}
	remaining time.Duration
	requests  chan int
	results   chan captureRead
	stop      chan struct{}
	detached  bool
}

type captureRead struct {
	data []byte
	err  error
}

func (r *captureReader) pump() {
	var buf [32 * 1024]byte
	for {
		select {
		case size := <-r.requests:
			n, err := r.source.Read(buf[:min(size, len(buf))])
			select {
			case r.results <- captureRead{buf[:n], err}:
				if err != nil {
					return
				}
				continue
			case <-r.stop:
			}
		case <-r.stop:
		}
		// Keep descendant writers alive until client cleanup closes the original pipe.
		if _, err := io.Copy(io.Discard, r.source); err != nil {
			return // A late read error only ends draining; the result is already final.
		}
		return
	}
}

func (r *captureReader) Read(p []byte) (int, error) {
	r.requests <- len(p)
	if r.exited != nil {
		select {
		case result := <-r.results:
			return copy(p, result.data), result.err
		case <-r.exited:
			r.exited = nil
		}
	}
	start := time.Now()
	timer := time.NewTimer(r.remaining)
	defer timer.Stop()
	select {
	case result := <-r.results:
		r.remaining -= time.Since(start)
		return copy(p, result.data), result.err
	case <-timer.C:
		r.detached = true
		return 0, io.EOF
	}
}

type retainedCapture struct {
	readers []io.Closer
	done    <-chan struct{}
}

// Registration happens before the conversation leaves the client's tracked set,
// so Close's Stop calls finish registration before it releases retained pipes.
func (c *Client) retainCapture(process proc.Process, done <-chan struct{}) {
	capture := &retainedCapture{done: done}
	for _, reader := range []io.Reader{process.Stdout(), process.Stderr()} {
		if closer, ok := reader.(io.Closer); ok {
			capture.readers = append(capture.readers, closer)
		}
	}
	c.mu.Lock()
	if c.captures == nil {
		c.captures = make(map[*retainedCapture]struct{})
	}
	c.captures[capture] = struct{}{}
	c.mu.Unlock()
	go func() {
		<-done
		c.mu.Lock()
		delete(c.captures, capture)
		c.mu.Unlock()
	}()
}

func (c *Client) closeCaptures() error {
	c.mu.Lock()
	captures := make([]*retainedCapture, 0, len(c.captures))
	for capture := range c.captures {
		captures = append(captures, capture)
	}
	c.captures = nil
	c.mu.Unlock()
	var closeErr error
	for _, capture := range captures {
		for _, reader := range capture.readers {
			if err := reader.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
				closeErr = errors.Join(closeErr, fmt.Errorf("close retained capture: %w", err))
			}
		}
		<-capture.done
	}
	return closeErr
}
