// Package proclog records subprocess stdout and stderr while preserving live
// stream readers for callers.
package proclog

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/grafana/a3/pkg/proc"
)

// Metadata names one captured process stream.
type Metadata struct {
	// Provider identifies the command or provider in the log filename.
	Provider string
	// ID identifies the a3 process in the log filename. Process IDs look like
	// a3-conversation-YYYYMMDDTHHMMSS-xxxxxxxxxxxx.
	ID string
	// PID is the conversation ID included in the log filename.
	PID int
	// PGID is the process group ID included in the log filename.
	PGID int
	// Stream is the stream name, usually stdout or stderr.
	Stream string
}

// Recorder writes captured process streams to log files.
type Recorder struct {
	// Dir is the directory for log files. Empty uses os.TempDir.
	Dir string
	// Now supplies the timestamp used in filenames. Empty uses time.Now.
	Now func() time.Time
}

// Capture copies reader into a new log file until EOF or ctx cancellation.
//
// It returns the log path and a done channel that receives the copy result.
func (r Recorder) Capture(ctx context.Context, meta Metadata, reader io.Reader) (string, <-chan error, error) {
	path, file, err := r.create(meta)
	if err != nil {
		return "", nil, err
	}

	done := make(chan error, 1)
	go func() {
		defer close(done)
		done <- copyWithContext(ctx, reader, file)
	}()
	return path, done, nil
}

// Wrap returns a Runner that records stdout and stderr for every started
// process.
func Wrap(next proc.Runner, rec Recorder) proc.Runner {
	return proc.RunnerFunc(func(ctx context.Context, spec proc.Command) (proc.Process, error) {
		process, err := next.Start(ctx, spec)
		if err != nil {
			return nil, err
		}
		return WrapProcess(ctx, spec, process, rec, Metadata{Provider: commandName(spec.Path)}), nil
	})
}

// WrapProcess records stdout and stderr from child and passes the same bytes
// through to callers of Stdout and Stderr.
func WrapProcess(ctx context.Context, spec proc.Command, child proc.Process, rec Recorder, meta Metadata) proc.Process {
	if meta.Provider == "" {
		meta.Provider = commandName(spec.Path)
	}
	meta.PID = child.PID()
	meta.PGID = child.PGID()

	p := &process{Process: child, rec: rec, paths: map[string]string{}}
	p.stdout = p.capture(ctx, meta, child.Stdout(), "stdout")
	p.stderr = p.capture(ctx, meta, child.Stderr(), "stderr")
	return p
}

type process struct {
	proc.Process
	rec    Recorder
	stdout io.Reader
	stderr io.Reader
	wg     sync.WaitGroup
	mu     sync.Mutex
	paths  map[string]string
}

func (p *process) Stdout() io.Reader {
	return p.stdout
}

func (p *process) Stderr() io.Reader {
	return p.stderr
}

func (p *process) Wait() error {
	err := p.Process.Wait()
	p.wg.Wait()
	return err
}

func (p *process) OutputLogPaths() map[string]string {
	p.mu.Lock()
	defer p.mu.Unlock()

	paths := make(map[string]string, len(p.paths))
	for stream, path := range p.paths {
		paths[stream] = path
	}
	return paths
}

func (p *process) capture(ctx context.Context, meta Metadata, reader io.Reader, stream string) io.Reader {
	pr, pw := io.Pipe()
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()

		meta.Stream = stream
		path, done, err := p.rec.captureToWriter(ctx, meta, reader, pw)
		if err != nil {
			if closeErr := pw.CloseWithError(err); closeErr != nil {
				err = errors.Join(err, closeErr)
			}
			return
		}
		p.mu.Lock()
		p.paths[stream] = path
		p.mu.Unlock()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			if closeErr := pw.CloseWithError(err); closeErr != nil {
				err = errors.Join(err, closeErr)
			}
		}
	}()
	return pr
}

func (r Recorder) captureToWriter(ctx context.Context, meta Metadata, reader io.Reader, passthrough io.Writer) (string, <-chan error, error) {
	path, file, err := r.create(meta)
	if err != nil {
		return "", nil, err
	}

	// The raw .log receives the full output verbatim, and the passthrough
	// stream carries it on to the caller.
	writers := []io.Writer{file, passthrough}
	logClosers := closers(file, passthrough)

	done := make(chan error, 1)
	go func() {
		defer close(done)
		done <- copyWithContext(ctx, reader, multiWriteCloser{
			Writer:  io.MultiWriter(writers...),
			closers: logClosers,
		})
	}()
	return path, done, nil
}

func (r Recorder) create(meta Metadata) (string, *os.File, error) {
	dir := r.Dir
	if dir == "" {
		dir = os.TempDir()
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, fmt.Errorf("create log dir: %w", err)
	}

	path := filepath.Join(dir, r.filename(meta))
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", nil, fmt.Errorf("create log file: %w", err)
	}
	return path, file, nil
}

type multiWriteCloser struct {
	io.Writer
	closers []io.Closer
}

func (w multiWriteCloser) Close() error {
	var err error
	for _, closer := range w.closers {
		err = errors.Join(err, closer.Close())
	}
	return err
}

func closers(file *os.File, passthrough io.Writer) []io.Closer {
	out := []io.Closer{file}
	if closer, ok := passthrough.(io.Closer); ok {
		out = append(out, closer)
	}
	return out
}

func (r Recorder) filename(meta Metadata) string {
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	return fmt.Sprintf("%s-%s-%s-pid%d-pgid%d-%s.log",
		now().UTC().Format("20060102T150405Z"),
		slug(meta.Provider),
		slug(meta.ID),
		meta.PID,
		meta.PGID,
		slug(meta.Stream),
	)
}

func copyWithContext(ctx context.Context, reader io.Reader, writer io.WriteCloser) error {
	defer writer.Close()

	buf := make([]byte, 32*1024)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		n, readErr := reader.Read(buf)
		if n > 0 {
			if _, err := writer.Write(buf[:n]); err != nil {
				return err
			}
		}
		if readErr == nil {
			continue
		}
		if readErr == io.EOF {
			return nil
		}
		return readErr
	}
}

func commandName(path string) string {
	if path == "" {
		return "process"
	}
	return filepath.Base(path)
}

var slugPattern = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

func slug(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "unknown"
	}
	value = slugPattern.ReplaceAllString(value, "-")
	value = strings.Trim(value, "-")
	if value == "" {
		return "unknown"
	}
	return value
}
