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
	RunID    string
	PID      int
	PGID     int
	Stream   string
}

type Recorder struct {
	Dir string
	Now func() time.Time
}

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

func Wrap(next cess.Runner, rec Recorder) cess.Runner {
	return cess.RunnerFunc(func(ctx context.Context, spec cess.Command) (cess.Process, error) {
		proc, err := next.Start(ctx, spec)
		if err != nil {
			return nil, err
		}
		return WrapProcess(ctx, spec, proc, rec, Metadata{Provider: commandName(spec.Path)}), nil
	})
}

func WrapProcess(ctx context.Context, spec cess.Command, proc cess.Process, rec Recorder, meta Metadata) cess.Process {
	if meta.Provider == "" {
		meta.Provider = commandName(spec.Path)
	}
	meta.PID = proc.PID()
	meta.PGID = proc.PGID()

	p := &process{Process: proc, rec: rec, paths: map[string]string{}}
	p.stdout = p.capture(ctx, meta, proc.Stdout(), "stdout")
	p.stderr = p.capture(ctx, meta, proc.Stderr(), "stderr")
	return p
}

type process struct {
	cess.Process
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

	// The raw .log always receives the full output. For stdout we additionally
	// produce a concise .summary.log that records only high-level activity
	// (chat in/out and tool use). stderr is diagnostics and gets no summary.
	writers := []io.Writer{file, passthrough}
	logClosers := closers(file, passthrough)
	if meta.Stream == "stdout" {
		summaryFile, sumErr := os.OpenFile(summaryPath(path), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if sumErr != nil {
			if closeErr := file.Close(); closeErr != nil {
				sumErr = errors.Join(sumErr, closeErr)
			}
			return "", nil, fmt.Errorf("create summary log file: %w", sumErr)
		}
		summary := newSummaryWriter(summaryFile)
		writers = append(writers, summary)
		// Close the summaryWriter first so it flushes its final buffered line,
		// then close the underlying file.
		logClosers = append(logClosers, summary, summaryFile)
	}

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
		slug(meta.RunID),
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
