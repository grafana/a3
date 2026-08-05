package agento11y

import (
	"context"

	"github.com/grafana/a3"
	sdk "github.com/grafana/agento11y/go/agento11y"
)

func ExampleNew() {
	telemetry := sdk.NewClient(sdk.Config{
		AgentName: "reviewer",
		Tags:      map[string]string{"service": "reviewer"},
	})
	defer telemetry.Shutdown(context.Background())

	hook, err := New(telemetry)
	if err != nil {
		panic(err)
	}
	client := a3.New(a3.WithHook(hook))
	defer client.Close()

	request := a3.Request{
		Provider: a3.Codex,
		Prompt:   "Review this repository.",
		Tags:     map[string]string{"repo": "a3"},
	}
	_ = request
}
