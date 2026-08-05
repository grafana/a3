package providers

import (
	"context"
	"errors"
	"testing"
)

func TestRunCancellableWriteFailsClosedBeforeWrite(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	closed := false
	wrote := false
	err := RunCancellableWrite(ctx, func() error {
		closed = true
		return nil
	}, func() error {
		wrote = true
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if !closed {
		t.Fatal("canceled write did not close its transport")
	}
	if wrote {
		t.Fatal("canceled write invoked the write callback")
	}
}
