package cesslog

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

	"github.com/grafana/a3/pkg/cess"
)

type Metadata struct {
	Provider string
	PID      int
	Stream   string
}

type Recorder struct {
	Dir string
	Now func() time.Time
}

func (r Recorder) Capture(ctx context.Context, meta Metadata, reader io.Reader) (string, <-chan error, error) {
	dir := r.Dir
	if dir == "" {
		dir = os.TempDir()
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", nil, fmt.Errorf("create log dir: %w", err)
	}

	path := filepath.Join(dir, r.filename(meta))
	file, err := os.Create(path)
	if err != nil {
		return "", nil, fmt.Errorf("create log file: %w", err)
	}

	done := make(chan error, 1)
	go func() {
		defer close(done)
		done <- copyWithContext(ctx, reader, file)
	}()
	return path, done, nil
}

func Wrap(next cess.Runner, rec Recorder) cess.Runner {
	return cess.RunnerFunc(func(ctx context.Context, spec cess.Command) (cess.Process, error) {
		proc, err := next.Start(ctx, spec)
		if err != nil {
			return nil, err
		}
		return WrapProcess(ctx, spec, proc, rec), nil
	})
}

func WrapProcess(ctx context.Context, spec cess.Command, proc cess.Process, rec Recorder) cess.Process {
	p := &process{Process: proc, rec: rec}
	p.stdout = p.capture(ctx, spec, proc.Stdout(), "stdout")
	p.stderr = p.capture(ctx, spec, proc.Stderr(), "stderr")
	return p
}

type process struct {
	cess.Process
	rec    Recorder
	stdout io.Reader
	stderr io.Reader
	wg     sync.WaitGroup
	mu     sync.Mutex
	err    error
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
	p.mu.Lock()
	defer p.mu.Unlock()
	return errors.Join(err, p.err)
}

func (p *process) capture(ctx context.Context, spec cess.Command, reader io.Reader, stream string) io.Reader {
	pr, pw := io.Pipe()
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()

		_, done, err := p.rec.captureToWriter(ctx, Metadata{
			Provider: commandName(spec.Path),
			PID:      p.PID(),
			Stream:   stream,
		}, reader, pw)
		if err != nil {
			err = fmt.Errorf("start %s output log: %w", stream, err)
			if closeErr := pw.CloseWithError(err); closeErr != nil {
				err = errors.Join(err, fmt.Errorf("close output log pipe: %w", closeErr))
			}
			p.record(err)
			return
		}
		if err := <-done; err != nil {
			p.record(fmt.Errorf("write %s output log: %w", stream, err))
		}
	}()
	return pr
}

func (p *process) record(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.err = errors.Join(p.err, err)
}

func (r Recorder) captureToWriter(ctx context.Context, meta Metadata, reader io.Reader, passthrough io.Writer) (string, <-chan error, error) {
	dir := r.Dir
	if dir == "" {
		dir = os.TempDir()
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", nil, fmt.Errorf("create log dir: %w", err)
	}

	path := filepath.Join(dir, r.filename(meta))
	file, err := os.Create(path)
	if err != nil {
		return "", nil, fmt.Errorf("create log file: %w", err)
	}

	done := make(chan error, 1)
	go func() {
		defer close(done)
		done <- copyWithContext(ctx, reader, multiWriteCloser{
			Writer:  io.MultiWriter(file, passthrough),
			closers: closers(file, passthrough),
		})
	}()
	return path, done, nil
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
	return fmt.Sprintf("%s-%s-pid%d-%s.log",
		now().UTC().Format("20060102T150405Z"),
		slug(meta.Provider),
		meta.PID,
		slug(meta.Stream),
	)
}

func copyWithContext(ctx context.Context, reader io.Reader, writer io.WriteCloser) error {
	done := make(chan error, 1)
	go func() {
		_, err := io.Copy(writer, reader)
		done <- errors.Join(err, writer.Close())
	}()

	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		closeErr, closed := closeReader(reader, ctx.Err())
		if closed {
			err := <-done
			return errors.Join(ctx.Err(), closeErr, err)
		}
		return errors.Join(ctx.Err(), closeErr, writer.Close())
	}
}

func closeReader(reader io.Reader, err error) (error, bool) {
	if closer, ok := reader.(interface{ CloseWithError(error) error }); ok {
		return closer.CloseWithError(err), true
	}
	if closer, ok := reader.(io.Closer); ok {
		return closer.Close(), true
	}
	return nil, false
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
