package a3

import (
	"context"
	"time"
)

type Provider string

const (
	ProviderClaude   Provider = "claude"
	ProviderCodex    Provider = "codex"
	ProviderGemini   Provider = "gemini"
	ProviderQwen     Provider = "qwen"
	ProviderOpencode Provider = "opencode"
	ProviderTestEcho Provider = "testecho"
)

type Request struct {
	Provider Provider
	Prompt   string
	Workdir  string
	// CommandPath overrides the provider executable path.
	CommandPath  string
	Conversation ConversationID
	ExtraArgs    []string
	Env          []string
	OutputLogDir string

	// TestEchoMode selects the internal test echo behavior. It is ignored by
	// production providers.
	TestEchoMode string
}

type Message struct {
	Text string
}

type EventType string

const (
	EventStarted EventType = "started"
	EventStdout  EventType = "stdout"
	EventStderr  EventType = "stderr"
	EventExit    EventType = "exit"
)

type Event struct {
	Type EventType
	Time time.Time
	Data string
}

type Result struct {
	RunID          string
	Provider       Provider
	Output         string
	Stderr         string
	ExitCode       int
	Conversation   ConversationID
	OutputLogPaths map[string]string
}

type Client struct {
	StateDir string
	runner   processRunner
}

func NewClient(opts ...Option) *Client {
	c := &Client{}
	for _, opt := range opts {
		opt(c)
	}
	if c.runner == nil {
		c.runner = osProcessRunner{}
	}
	return c
}

type Option func(*Client)

func WithStateDir(dir string) Option {
	return func(c *Client) { c.StateDir = dir }
}

func WithProcessRunner(r processRunner) Option {
	return func(c *Client) { c.runner = r }
}

func (c *Client) Ask(ctx context.Context, req Request) (Result, error) {
	run, err := c.Start(ctx, req)
	if err != nil {
		return Result{}, err
	}
	if askUsesStdin(req) {
		if err := run.Send(ctx, Message{Text: req.Prompt}); err != nil {
			_ = run.Kill(context.Background())
			return Result{}, err
		}
		_ = run.closeInput()
	}
	return run.Wait(ctx)
}

func askUsesStdin(req Request) bool {
	return req.Provider == ProviderTestEcho && req.Prompt != "" && (req.TestEchoMode == "" || req.TestEchoMode == "echo")
}
