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

const maxProcessLineBytes = 16 * 1024 * 1024

type processRunner interface {
	StartProcess(context.Context, CommandSpec) (proc.Process, error)
}

type osProcessRunner struct{}
type processOwnerContextKey struct{}

func (osProcessRunner) StartProcess(ctx context.Context, spec CommandSpec) (proc.Process, error) {
	env := spec.Env
	if owner, ok := ctx.Value(processOwnerContextKey{}).(string); ok {
		env = append(append([]string(nil), env...), proc.OwnerEnv+"="+owner)
	}
	return proc.Start(ctx, proc.Command{
		Path:    spec.Path,
		Args:    spec.Args,
		Env:     env,
		Workdir: spec.Workdir,
	})
}

func exitCodeFromError(err error) int {
	return proc.ExitCode(err)
}

func scanLines(r io.Reader, typ EventType, emit func(Event)) error {
	sc := bufio.NewScanner(r)
	// Scanner needs one additional byte to observe the newline after a token at
	// the documented limit.
	sc.Buffer(make([]byte, 0, 64*1024), maxProcessLineBytes+1)
	for sc.Scan() {
		emit(Event{Type: typ, Time: time.Now(), Data: sc.Text()})
	}
	return sc.Err()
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
