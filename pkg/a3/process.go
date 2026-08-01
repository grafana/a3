package a3

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/grafana/a3/pkg/proc"
)

type processRunner interface {
	StartProcess(context.Context, CommandSpec) (proc.Process, error)
}

type osProcessRunner struct{}

func (osProcessRunner) StartProcess(ctx context.Context, spec CommandSpec) (proc.Process, error) {
	return proc.Start(ctx, proc.Command{
		Path:    spec.Path,
		Args:    spec.Args,
		Env:     spec.Env,
		Workdir: spec.Workdir,
	})
}

func exitCodeFromError(err error) int {
	return proc.ExitCode(err)
}

func scanLines(r io.Reader, typ EventType, emit func(Event)) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		emit(Event{Type: typ, Time: time.Now(), Data: sc.Text()})
	}
}

func normalizeInput(text string) string {
	if text == "" || strings.HasSuffix(text, "\n") {
		return text
	}
	return text + "\n"
}

func waitContext(ctx context.Context, done <-chan struct{}) error {
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func signalName(sig os.Signal) string {
	if sig == nil {
		return ""
	}
	return fmt.Sprint(sig)
}

var _ = signalName
