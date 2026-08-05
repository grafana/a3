package a3

import (
	"context"
	"sync"
	"testing"
)

func TestConversationHooksAreSingleAdditiveLifecycleCallback(t *testing.T) {
	t.Parallel()

	type contextKey string
	type observation struct {
		name        string
		kind        ConversationLifecycleEventKind
		contextStep int
	}

	var mu sync.Mutex
	var observations []observation
	record := func(name string) ConversationHooks {
		return func(ctx context.Context, event ConversationLifecycleEvent) context.Context {
			step, _ := ctx.Value(contextKey(name)).(int)
			mu.Lock()
			observations = append(observations, observation{
				name:        name,
				kind:        event.Kind,
				contextStep: step,
			})
			mu.Unlock()
			return context.WithValue(ctx, contextKey(name), step+1)
		}
	}

	fake := newFakeRunner()
	client, cleanup := newTestClient(
		withProcessRunner(fake),
		WithStateDir(t.TempDir()),
		WithConversationHooks(record("first")),
		WithConversationHooks(func(context.Context, ConversationLifecycleEvent) context.Context {
			panic("hook panic")
		}),
		WithConversationHooks(record("second")),
	)
	defer cleanup()

	process, err := client.Start(context.Background(), Request{Provider: TestEcho})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	<-process.ready
	subprocess.stdout.WriteString("answer\n")
	subprocess.finish(nil)
	if _, err := process.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	for _, name := range []string{"first", "second"} {
		var sequence []observation
		for _, got := range observations {
			if got.name == name {
				sequence = append(sequence, got)
			}
		}
		if len(sequence) < 3 {
			t.Fatalf("%s observations = %#v, want started, activity, and finished events", name, sequence)
		}
		if sequence[0].kind != ConversationLifecycleStarted {
			t.Fatalf("%s first event = %q, want started", name, sequence[0].kind)
		}
		if sequence[len(sequence)-1].kind != ConversationLifecycleFinished {
			t.Fatalf("%s final event = %q, want finished", name, sequence[len(sequence)-1].kind)
		}
		for index, got := range sequence {
			if got.contextStep != index {
				t.Fatalf("%s event %d context step = %d, want %d; observations = %#v", name, index, got.contextStep, index, sequence)
			}
		}
	}
}
