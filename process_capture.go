package a3

import (
	"errors"
	"fmt"
	"io"
	"os"
	"sync/atomic"

	"github.com/grafana/a3/pkg/proc"
)

// drainingCaptureReader switches to constant-memory discard after the turn
// finishes. Keeping the read end open avoids SIGPIPE in surviving descendants.
type drainingCaptureReader struct {
	io.Reader
	detached *atomic.Bool
}

func (r *drainingCaptureReader) Read(p []byte) (int, error) {
	if !r.detached.Load() {
		return r.Reader.Read(p)
	}
	if _, err := io.Copy(io.Discard, r.Reader); err != nil {
		return 0, err
	}
	return 0, io.EOF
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
