package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/grafana/a3"
	agento11y "github.com/grafana/a3/instrumentation/agento11y"
	"github.com/grafana/a3/pkg/codex"
	"github.com/grafana/a3/pkg/cursorsdk"
	sdk "github.com/grafana/agento11y/go/agento11y"
)

// version may be set at link time with -ldflags "-X main.version=...".
// Release builds installed from a module version use Go build metadata instead.
var version string

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, os.Stdin))
}

func run(args []string, stdout, stderr io.Writer, stdin io.Reader) int {
	cfg, err := runConfigFromEnv()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	return runWithConfig(args, stdout, stderr, stdin, cfg)
}

type runConfig struct {
	testEchoBin            string
	color                  bool
	newClient              func(...a3.Option) (*a3.Client, func() error)
	newAgentO11yClient     func(sdk.Config) *sdk.Client
	agentO11yConfigFromEnv func() (sdk.Config, error)
}

func runConfigFromEnv() (runConfig, error) {
	return runConfig{
		testEchoBin: os.Getenv("A3_TESTECHO_BIN"),
		color:       colorEnabled(),
	}, nil
}

func runWithConfig(args []string, stdout, stderr io.Writer, stdin io.Reader, cfg runConfig) (code int) {
	if len(args) == 0 {
		usage(stderr)
		return 2
	}

	switch args[0] {
	case "--help", "-h":
		if len(args) != 1 {
			fmt.Fprintln(stderr, "help accepts no arguments")
			return 2
		}
		usage(stdout)
		return 0
	case "--version", "version":
		return runVersion(args[1:], stdout, stderr)
	}

	eventTap := newCLIConversationEventTap()
	newClient := cfg.newClient
	if newClient == nil {
		newClient = func(opts ...a3.Option) (*a3.Client, func() error) {
			client := a3.New(opts...)
			return client, client.Close
		}
	}
	client, cleanup := newClient(
		a3.WithHook(eventTap.Hook),
	)
	defer func() {
		if err := cleanup(); err != nil {
			fmt.Fprintf(stderr, "cleanup a3 client: %v\n", err)
			if code == 0 {
				code = 1
			}
		}
	}()
	ctx := context.Background()

	switch args[0] {
	case "ask":
		return runAsk(ctx, client, eventTap, args[1:], stdout, stderr, stdin, cfg)
	case "run":
		return runInteractive(ctx, client, eventTap, args[1:], stdout, stderr, stdin, cfg)
	case "providers":
		return runProviders(ctx, args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "unknown command %q\n", args[0])
		usage(stderr)
		return 2
	}
}

func runVersion(args []string, stdout, stderr io.Writer) int {
	if len(args) != 0 {
		fmt.Fprintln(stderr, "version accepts no arguments")
		return 2
	}
	info, ok := debug.ReadBuildInfo()
	fmt.Fprintf(stdout, "a3 version %s\n", resolveVersion(version, info, ok))
	return 0
}

func resolveVersion(override string, info *debug.BuildInfo, infoOK bool) string {
	if override != "" {
		return override
	}
	if !infoOK || info == nil || info.Main.Version == "" || info.Main.Version == "(devel)" {
		return "devel"
	}
	return info.Main.Version
}

func runAsk(ctx context.Context, client *a3.Client, eventTap *cliConversationEventTap, args []string, stdout, stderr io.Writer, stdin io.Reader, cfg runConfig) int {
	fs := flag.NewFlagSet("ask", flag.ContinueOnError)
	fs.SetOutput(stderr)
	flags := requestFlags(fs, cfg)
	parseArgs, err := flags.prepareArgs(args)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if err := fs.Parse(parseArgs); err != nil {
		return 2
	}
	client, cleanup, err := clientForFlags(client, eventTap, flags, cfg)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	defer func() { _ = cleanup() }()
	prompts, code, err := promptInputs("ask", flags.promptFiles, fs.Args(), stdin)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return code
	}

	req, err := flags.request()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	req.InteractionHandler = unattendedInteractionHandler
	if len(prompts) > 1 {
		return runAskBatch(ctx, client, req, prompts, stdout, stderr, flags.rawOutput)
	}

	req.Prompt = prompts[0].Text
	result, err := clientAsk(ctx, client, eventTap, req, stdout, stderr, flags.streamOutput, flags.rawOutput, cfg.color)
	if err != nil {
		if !flags.streamOutput {
			fmt.Fprint(stderr, result.Stderr)
		}
		fmt.Fprintln(stderr, err)
		if result.ExitCode > 0 {
			return result.ExitCode
		}
		return 1
	}
	if !flags.streamOutput {
		fmt.Fprint(stdout, resultDisplay(result, flags.rawOutput))
	}
	return commandExitCode(result)
}

func commandExitCode(result a3.Result) int {
	if result.ExitOK {
		return 0
	}
	if result.ExitCode > 0 {
		return result.ExitCode
	}
	return 1
}

func runAskBatch(ctx context.Context, client *a3.Client, req a3.Request, prompts []promptValue, stdout, stderr io.Writer, raw bool) int {
	return runAskBatchConversations(ctx, clientPromptStarter{client: client}, req, prompts, stdout, stderr, raw)
}

const cliBatchConcurrency = 3

type cliPromptStarter interface {
	StartPrompt(context.Context, a3.Request, string) (cliStartedConversation, error)
}

type cliStartedConversation interface {
	Wait(context.Context) (a3.Result, error)
}

type clientPromptStarter struct {
	client *a3.Client
}

func (s clientPromptStarter) StartPrompt(ctx context.Context, base a3.Request, prompt string) (cliStartedConversation, error) {
	req := base
	req.Prompt = prompt
	process, err := s.client.Start(ctx, req)
	if err != nil {
		return nil, err
	}
	return &startedClientConversation{Conversation: process, request: req}, nil
}

type startedPromptConversation struct {
	source  string
	process cliStartedConversation
}

type completedPromptConversation struct {
	startedPromptConversation
	result a3.Result
	err    error
}

func runAskBatchConversations(ctx context.Context, starter cliPromptStarter, req a3.Request, prompts []promptValue, stdout, stderr io.Writer, raw bool) int {
	completed := make(chan completedPromptConversation, len(prompts))
	outstanding := 0
	next := 0
	for next < len(prompts) || outstanding > 0 {
		for next < len(prompts) && outstanding < cliBatchConcurrency {
			prompt := prompts[next]
			process, err := starter.StartPrompt(ctx, req, prompt.Text)
			if err != nil {
				fmt.Fprintf(stderr, "start prompt file %s: %v\n", prompt.Source, err)
				return 1
			}
			outstanding++
			go waitStartedPromptConversation(ctx, startedPromptConversation{source: prompt.Source, process: process}, completed)
			next++
		}

		if outstanding == 0 {
			continue
		}

		done := <-completed
		outstanding--
		if done.err != nil {
			fmt.Fprint(stderr, done.result.Stderr)
			fmt.Fprintf(stderr, "prompt file %s: %v\n", done.source, done.err)
			if done.result.ExitCode > 0 {
				return done.result.ExitCode
			}
			return 1
		}
		fmt.Fprint(stdout, resultDisplay(done.result, raw))
	}
	return 0
}

type startedClientConversation struct {
	*a3.Conversation
	request a3.Request
}

func (p *startedClientConversation) Wait(ctx context.Context) (a3.Result, error) {
	input := p.Input()
	if cliAskUsesStdin(p.request) {
		if _, err := io.WriteString(input, p.request.Prompt); err != nil {
			_ = p.Stop(context.Background(), true)
			return a3.Result{}, err
		}
	}
	if err := input.Close(); err != nil {
		_ = p.Stop(context.Background(), true)
		return a3.Result{}, err
	}
	return p.Conversation.Wait(ctx)
}

func waitStartedPromptConversation(ctx context.Context, process startedPromptConversation, completed chan<- completedPromptConversation) {
	result, err := process.process.Wait(ctx)
	completed <- completedPromptConversation{
		startedPromptConversation: process,
		result:                    result,
		err:                       err,
	}
}

func resultDisplay(result a3.Result, raw bool) string {
	if raw || result.Message == "" {
		return result.Output
	}
	return result.Message
}

// colorEnabled reports whether the compact stream view should emit ANSI colour.
// GitHub Actions renders ANSI in its log viewer, so colour is on by default; the
// conventional NO_COLOR environment variable turns it off.
func colorEnabled() bool {
	_, disabled := os.LookupEnv("NO_COLOR")
	return !disabled
}

func clientAsk(ctx context.Context, client *a3.Client, eventTap *cliConversationEventTap, req a3.Request, stdout, stderr io.Writer, streamOutput, rawOutput, color bool) (a3.Result, error) {
	run, err := client.Start(ctx, req)
	if err != nil {
		return a3.Result{}, err
	}

	waitDone := make(chan struct{})
	handleRunSignals(run, waitDone, nil)

	var eventsDone <-chan struct{}
	if streamOutput {
		renderer := newStreamRenderer(stdout, rawOutput, !rawOutput && color)
		renderer.Prompt(req.Prompt)

		done := make(chan struct{})
		eventsDone = done
		go func() {
			defer close(done)
			if rawOutput {
				for ev := range eventTap.Subscribe(run.ID()) {
					switch ev.Type {
					case a3.EventStdout:
						renderer.Line(ev)
					case a3.EventStderr:
						fmt.Fprintln(stderr, ev.Data)
					}
				}
				_ = renderer.Close()
				return
			}

			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				for event := range run.Stream(context.Background()) {
					renderer.Stream(event)
				}
			}()
			go func() {
				defer wg.Done()
				for event := range eventTap.Subscribe(run.ID()) {
					if event.Type == a3.EventStderr {
						fmt.Fprintln(stderr, event.Data)
					}
				}
			}()
			wg.Wait()
			_ = renderer.Close()
		}()
	}
	finishEvents := func() {
		eventTap.Close(run.ID())
		if eventsDone != nil {
			<-eventsDone
		}
	}

	prompt := ""
	if cliAskUsesStdin(req) {
		prompt = req.Prompt
	}
	input := run.Input()
	if prompt != "" {
		if _, err := io.WriteString(input, prompt); err != nil {
			_ = run.Stop(context.Background(), true)
			close(waitDone)
			finishEvents()
			return a3.Result{}, err
		}
	}
	if err := input.Close(); err != nil {
		_ = run.Stop(context.Background(), true)
		close(waitDone)
		finishEvents()
		return a3.Result{}, err
	}

	result, err := run.Wait(ctx)
	close(waitDone)
	if err != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		if killErr := run.Stop(context.Background(), true); killErr != nil {
			finishEvents()
			return result, err
		}
		result, _ = run.Wait(context.Background())
	}
	finishEvents()
	return result, err
}

func hasLongFlag(args []string, name string) bool {
	for _, arg := range args {
		if arg == name || strings.HasPrefix(arg, name+"=") {
			return true
		}
	}
	return false
}

func cliAskUsesStdin(req a3.Request) bool {
	return req.Provider == a3.TestEcho && req.Prompt != "" && (len(req.ExtraArgs) == 0 || req.ExtraArgs[0] == "echo")
}

type inverseBoolFlag struct {
	target *bool
}

func (f inverseBoolFlag) IsBoolFlag() bool {
	return true
}

func (f inverseBoolFlag) Set(value string) error {
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return err
	}
	*f.target = !parsed
	return nil
}

func (f inverseBoolFlag) String() string {
	if f.target == nil {
		return "false"
	}
	return strconv.FormatBool(!*f.target)
}

type stringListFlag struct {
	values *[]string
}

func (f stringListFlag) Set(value string) error {
	*f.values = append(*f.values, value)
	return nil
}

func (f stringListFlag) String() string {
	if f.values == nil {
		return ""
	}
	return strings.Join(*f.values, ",")
}

func runInteractive(ctx context.Context, client *a3.Client, eventTap *cliConversationEventTap, args []string, stdout, stderr io.Writer, stdin io.Reader, cfg runConfig) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	flags := requestFlags(fs, cfg)
	parseArgs, err := flags.prepareArgs(args)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if err := fs.Parse(parseArgs); err != nil {
		return 2
	}
	client, cleanup, err := clientForFlags(client, eventTap, flags, cfg)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	defer func() { _ = cleanup() }()
	prompts, code, err := promptInputs("run", flags.promptFiles, fs.Args(), stdin)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return code
	}

	req, err := flags.request()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	req.Prompt = prompts[0].Text
	run, err := client.Start(ctx, req)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}

	renderer := newStreamRenderer(stdout, flags.rawOutput, !flags.rawOutput && cfg.color)
	inputCtx, cancelInput := context.WithCancel(ctx)
	defer cancelInput()
	interactions := make(chan a3.InteractionEvent)
	stream := run.Stream(context.Background())
	eventsDone := make(chan struct{})
	go func() {
		defer close(eventsDone)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			defer close(interactions)
			for event := range stream {
				if interaction, ok := event.(a3.InteractionEvent); ok && interaction.Status == a3.StatusRunning {
					// Register the prompt before displaying it so an immediate reply
					// cannot become ordinary input to the agent.
					select {
					case interactions <- interaction:
					case <-inputCtx.Done():
					}
				}
				if !flags.rawOutput {
					renderer.Stream(event)
				}
			}
		}()
		go func() {
			defer wg.Done()
			for event := range eventTap.Subscribe(run.ID()) {
				if flags.rawOutput && event.Type == a3.EventStdout {
					renderer.Line(event)
				}
				if event.Type == a3.EventStderr {
					fmt.Fprintln(stderr, event.Data)
				}
			}
		}()
		wg.Wait()
		_ = renderer.Close()
	}()

	// Claim the input stream before Wait. Wait closes input automatically when
	// no caller has requested it; doing this inside the goroutine races that
	// automatic close against the first stdin line.
	input := run.Input()
	go forwardInteractiveInput(inputCtx, stdin, input, run, interactions, stderr)

	waitDone := make(chan struct{})
	handleInteractiveSignals(run, waitDone, cancelInput)

	result, err := run.Wait(context.Background())
	close(waitDone)
	cancelInput()
	eventTap.Close(run.ID())
	<-eventsDone
	if err != nil {
		fmt.Fprintln(stderr, err)
		if result.ExitCode > 0 {
			return result.ExitCode
		}
		return 1
	}
	return commandExitCode(result)
}

func handleInteractiveSignals(run *a3.Conversation, waitDone <-chan struct{}, cancelInput context.CancelFunc) {
	handleRunSignals(run, waitDone, cancelInput)
}

type runStopper interface {
	Stop(context.Context, bool) error
}

func handleRunSignals(run runStopper, waitDone <-chan struct{}, beforeGraceful func()) {
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)

	go func() {
		defer signal.Stop(sigCh)
		handleRunSignalChannel(run, waitDone, sigCh, beforeGraceful)
	}()
}

func handleRunSignalChannel(run runStopper, waitDone <-chan struct{}, sigCh <-chan os.Signal, beforeGraceful func()) {
	var once sync.Once
	gracefulStarted := false
	for {
		select {
		case <-waitDone:
			return
		case <-sigCh:
			if gracefulStarted {
				_ = run.Stop(context.Background(), true)
				return
			}
			gracefulStarted = true
			if beforeGraceful != nil {
				beforeGraceful()
			}
			once.Do(func() {
				go func() {
					_ = run.Stop(context.Background(), false)
				}()
			})
		}
	}
}

func runProviders(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) != 0 {
		fmt.Fprintln(stderr, "providers accepts no arguments")
		return 2
	}
	providers, err := a3.DiscoverProviders(ctx)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintln(stdout, "PROVIDER\tAVAILABLE\tCOMMAND\tPATH")
	for _, provider := range providers {
		available := "no"
		if provider.Available {
			available = "yes"
		}
		fmt.Fprintf(stdout, "%s\t%s\t%s\t%s\n", provider.Provider, available, provider.Command, provider.Path)
	}
	return 0
}

type requestFlagValues struct {
	provider            string
	model               string
	sandbox             string
	continuation        string
	workdir             string
	mode                string
	permissionAutoreply string
	streamOutput        bool
	rawOutput           bool
	promptFiles         []string
	extraArgs           []string
	testEchoBin         string
	o11yEndpoint        string
	o11yProtocol        string
	o11yAuthMode        string
	o11yTenantID        string
	o11yTags            []string
}

func requestFlags(fs *flag.FlagSet, cfg runConfig) *requestFlagValues {
	workdir, err := os.Getwd()
	if err != nil {
		workdir = ""
	}
	values := &requestFlagValues{workdir: workdir, testEchoBin: cfg.testEchoBin}
	fs.StringVar(&values.provider, "provider", "", "provider")
	fs.StringVar(&values.continuation, "continuation", "", "provider-native session or thread ID")
	fs.StringVar(&values.workdir, "workdir", workdir, "working directory")
	fs.StringVar(&values.mode, "testecho-mode", "", "test echo mode")
	fs.StringVar(&values.permissionAutoreply, "permission-autoreply", "off", "permission autoreply: off, deny, or approve")
	fs.StringVar(&values.o11yEndpoint, "o11y-endpoint", "", "Agent Observability endpoint; also enables telemetry (default: AGENTO11Y_ENDPOINT)")
	fs.StringVar(&values.o11yProtocol, "o11y-protocol", "", "Agent Observability transport: grpc or http (default: AGENTO11Y_PROTOCOL)")
	fs.StringVar(&values.o11yAuthMode, "o11y-auth-mode", "", "Agent Observability auth mode: none, tenant, bearer, or basic (default: AGENTO11Y_AUTH_MODE)")
	fs.StringVar(&values.o11yTenantID, "o11y-tenant-id", "", "Agent Observability tenant ID (default: AGENTO11Y_AUTH_TENANT_ID)")
	fs.Var(stringListFlag{values: &values.o11yTags}, "o11y-tag", "key=value static telemetry tag; repeat for multiple tags")
	registerStreamOutputFlags(fs, &values.streamOutput, &values.rawOutput)
	fs.Var(stringListFlag{values: &values.promptFiles}, "prompt-file", "read the initial prompt from this file, or - for stdin with ask; repeat with ask to run independent prompts and print results as they finish")
	return values
}

func registerStreamOutputFlags(fs *flag.FlagSet, stream, raw *bool) {
	fs.BoolVar(stream, "stream-output", true, "stream provider stdout and stderr while the run is active")
	fs.Var(inverseBoolFlag{target: stream}, "no-stream-output", "buffer provider stdout and stderr until the run exits")
	fs.BoolVar(raw, "raw", false, "emit the raw provider stdout stream instead of the compact conversation view")
}

func (v *requestFlagValues) prepareArgs(args []string) ([]string, error) {
	selected := providerValue(args)
	parseArgs, model, sandbox, err := extractManagedRequestArgs(args, selected)
	if err != nil {
		return nil, err
	}
	parseArgs, extraArgs, err := extractProviderPrefixedArgs(parseArgs, selected)
	if err != nil {
		return nil, err
	}
	v.model = model
	v.sandbox = sandbox
	v.extraArgs = extraArgs
	return parseArgs, nil
}

func (v *requestFlagValues) request() (a3.Request, error) {
	autoreply := a3.PermissionAutoreply(v.permissionAutoreply)
	switch autoreply {
	case "", a3.PermissionAutoreplyOff, a3.PermissionAutoreplyDeny, a3.PermissionAutoreplyApprove:
	default:
		return a3.Request{}, fmt.Errorf("invalid permission autoreply %q: want off, deny, or approve", autoreply)
	}
	extraArgs := append([]string(nil), v.extraArgs...)
	if v.provider == string(a3.TestEcho) && v.mode != "" {
		extraArgs = append([]string{v.mode}, extraArgs...)
	}
	req := a3.Request{
		Provider:            a3.Provider(v.provider),
		Model:               v.model,
		Continuation:        a3.Continuation(v.continuation),
		Workdir:             v.workdir,
		ExtraArgs:           extraArgs,
		PermissionAutoreply: autoreply,
	}
	if req.Provider == a3.Codex {
		req.Codex.Sandbox = codex.Sandbox(v.sandbox)
	}
	if req.Provider == a3.CursorSDK {
		switch v.sandbox {
		case "", "default":
			req.CursorSDK.Sandbox = cursorsdk.SandboxDefault
		case "on":
			req.CursorSDK.Sandbox = cursorsdk.SandboxEnabled
		case "off":
			req.CursorSDK.Sandbox = cursorsdk.SandboxDisabled
		default:
			return a3.Request{}, fmt.Errorf("invalid cursor-sdk sandbox %q: want default, on, or off", v.sandbox)
		}
	}
	if req.Provider == a3.TestEcho {
		req.CommandPath = v.testEchoBin
	}
	return req, nil
}

func (v *requestFlagValues) clientOptions(cfg runConfig) ([]a3.Option, func() error, error) {
	enabled := strings.TrimSpace(v.o11yEndpoint) != "" || strings.TrimSpace(os.Getenv("AGENTO11Y_ENDPOINT")) != ""
	hasOptions := v.o11yProtocol != "" || v.o11yAuthMode != "" || v.o11yTenantID != "" || len(v.o11yTags) > 0
	if !enabled {
		if hasOptions {
			return nil, nil, errors.New("Agent Observability options require --o11y-endpoint or AGENTO11Y_ENDPOINT")
		}
		return nil, func() error { return nil }, nil
	}

	configFromEnv := cfg.agentO11yConfigFromEnv
	if configFromEnv == nil {
		configFromEnv = sdk.ConfigFromEnv
	}
	sdkConfig, err := configFromEnv()
	if err != nil {
		return nil, nil, fmt.Errorf("Agent Observability environment: %w", err)
	}
	if endpoint := strings.TrimSpace(v.o11yEndpoint); endpoint != "" {
		sdkConfig.GenerationExport.Endpoint = endpoint
	}
	if protocol := strings.ToLower(strings.TrimSpace(v.o11yProtocol)); protocol != "" {
		switch sdk.GenerationExportProtocol(protocol) {
		case sdk.GenerationExportProtocolGRPC, sdk.GenerationExportProtocolHTTP:
			sdkConfig.GenerationExport.Protocol = sdk.GenerationExportProtocol(protocol)
		default:
			return nil, nil, fmt.Errorf("invalid --o11y-protocol %q (want grpc or http)", v.o11yProtocol)
		}
	}
	if mode := strings.ToLower(strings.TrimSpace(v.o11yAuthMode)); mode != "" {
		switch sdk.ExportAuthMode(mode) {
		case sdk.ExportAuthModeNone, sdk.ExportAuthModeTenant, sdk.ExportAuthModeBearer, sdk.ExportAuthModeBasic:
			sdkConfig.GenerationExport.Auth.Mode = sdk.ExportAuthMode(mode)
		default:
			return nil, nil, fmt.Errorf("invalid --o11y-auth-mode %q (want none, tenant, bearer, or basic)", v.o11yAuthMode)
		}
	}
	if tenantID := strings.TrimSpace(v.o11yTenantID); tenantID != "" {
		sdkConfig.GenerationExport.Auth.TenantID = tenantID
	}
	tags, err := splitO11yTags(v.o11yTags)
	if err != nil {
		return nil, nil, err
	}
	if sdkConfig.Tags == nil && len(tags) > 0 {
		sdkConfig.Tags = make(map[string]string, len(tags))
	}
	for key, value := range tags {
		sdkConfig.Tags[key] = value
	}
	if err := validateAgentO11yAuth(sdkConfig.GenerationExport.Auth); err != nil {
		return nil, nil, err
	}

	newSDKClient := cfg.newAgentO11yClient
	if newSDKClient == nil {
		newSDKClient = sdk.NewClient
	}
	sdkClient := newSDKClient(sdkConfig)
	hook, err := agento11y.New(sdkClient)
	if err != nil {
		return nil, nil, err
	}
	return []a3.Option{a3.WithHook(hook)}, func() error {
		return sdkClient.Shutdown(context.Background())
	}, nil
}

func validateAgentO11yAuth(auth sdk.AuthConfig) error {
	switch auth.Mode {
	case "", sdk.ExportAuthModeNone:
		return nil
	case sdk.ExportAuthModeTenant:
		if strings.TrimSpace(auth.TenantID) == "" {
			return errors.New("Agent Observability tenant auth requires --o11y-tenant-id or AGENTO11Y_AUTH_TENANT_ID")
		}
	case sdk.ExportAuthModeBearer:
		if strings.TrimSpace(auth.BearerToken) == "" {
			return errors.New("Agent Observability bearer auth requires AGENTO11Y_AUTH_TOKEN")
		}
	case sdk.ExportAuthModeBasic:
		if strings.TrimSpace(auth.BasicPassword) == "" {
			return errors.New("Agent Observability basic auth requires AGENTO11Y_AUTH_TOKEN")
		}
		if strings.TrimSpace(auth.BasicUser) == "" && strings.TrimSpace(auth.TenantID) == "" {
			return errors.New("Agent Observability basic auth requires AGENTO11Y_AUTH_TENANT_ID")
		}
	default:
		return fmt.Errorf("invalid Agent Observability auth mode %q", auth.Mode)
	}
	return nil
}

func clientForFlags(existing *a3.Client, eventTap *cliConversationEventTap, flags *requestFlagValues, cfg runConfig) (*a3.Client, func() error, error) {
	opts, telemetryCleanup, err := flags.clientOptions(cfg)
	if err != nil {
		return nil, nil, err
	}
	if len(opts) == 0 {
		return existing, telemetryCleanup, nil
	}
	newClient := cfg.newClient
	if newClient == nil {
		newClient = func(options ...a3.Option) (*a3.Client, func() error) {
			client := a3.New(options...)
			return client, client.Close
		}
	}
	options := append([]a3.Option{a3.WithHook(eventTap.Hook)}, opts...)
	client, clientCleanup := newClient(options...)
	return client, func() error {
		return errors.Join(clientCleanup(), telemetryCleanup())
	}, nil
}

func extractManagedRequestArgs(args []string, selected a3.Provider) ([]string, string, string, error) {
	parseArgs := make([]string, 0, len(args))
	var model, sandbox string
	for i := 0; i < len(args); i++ {
		provider, _, name, flagName, hasValue := providerNativeArg(args[i])
		managed := name == "model" || (provider == a3.Codex || provider == a3.CursorSDK) && name == "sandbox"
		if provider == "" || !managed {
			parseArgs = append(parseArgs, args[i])
			continue
		}
		if selected != provider {
			return nil, "", "", fmt.Errorf("%s requires --provider %s", flagName, provider)
		}
		value := ""
		if hasValue {
			_, value, _ = strings.Cut(args[i], "=")
		} else {
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				return nil, "", "", fmt.Errorf("%s requires a value", flagName)
			}
			i++
			value = args[i]
		}
		if value == "" {
			return nil, "", "", fmt.Errorf("%s requires a value", flagName)
		}
		if name == "model" {
			model = value
		} else {
			sandbox = value
		}
	}
	return parseArgs, model, sandbox, nil
}

func splitO11yTags(raw []string) (map[string]string, error) {
	tags := make(map[string]string)
	for _, value := range raw {
		for _, part := range strings.Split(value, ",") {
			trimmed := strings.TrimSpace(part)
			if trimmed == "" {
				continue
			}
			key, tagValue, ok := strings.Cut(trimmed, "=")
			key = strings.TrimSpace(key)
			if !ok || key == "" {
				return nil, fmt.Errorf("invalid o11y tag %q (want key=value)", trimmed)
			}
			tags[key] = tagValue
		}
	}
	return tags, nil
}

type promptValue struct {
	Source string
	Text   string
}

func promptInputs(command string, promptFiles []string, args []string, stdin io.Reader) ([]promptValue, int, error) {
	if len(promptFiles) > 0 && len(args) > 0 {
		return nil, 2, fmt.Errorf("cannot use prompt and --prompt-file together")
	}

	if len(promptFiles) > 0 {
		if command == "run" && len(promptFiles) > 1 {
			return nil, 2, fmt.Errorf("run accepts at most one --prompt-file")
		}
		prompts := make([]promptValue, 0, len(promptFiles))
		for _, promptFile := range promptFiles {
			if promptFile == "-" {
				if len(promptFiles) > 1 {
					return nil, 2, fmt.Errorf("cannot use --prompt-file - with other prompt files")
				}
				if command == "run" {
					return nil, 2, fmt.Errorf("run --prompt-file - cannot read the initial prompt from stdin")
				}
				data, err := io.ReadAll(stdin)
				if err != nil {
					return nil, 1, fmt.Errorf("read prompt from stdin: %w", err)
				}
				return []promptValue{{Source: promptFile, Text: string(data)}}, 0, nil
			}

			data, err := os.ReadFile(promptFile)
			if err != nil {
				return nil, 1, fmt.Errorf("read prompt file %s: %w", promptFile, err)
			}
			prompts = append(prompts, promptValue{Source: promptFile, Text: string(data)})
		}
		return prompts, 0, nil
	}

	switch command {
	case "ask":
		if len(args) != 1 {
			return nil, 2, fmt.Errorf("ask requires exactly one prompt")
		}
		return []promptValue{{Text: args[0]}}, 0, nil
	case "run":
		if len(args) > 1 {
			return nil, 2, fmt.Errorf("run accepts at most one prompt")
		}
		if len(args) == 1 {
			return []promptValue{{Text: args[0]}}, 0, nil
		}
		return []promptValue{{}}, 0, nil
	default:
		return nil, 2, fmt.Errorf("unknown prompt command %q", command)
	}
}

func providerValue(args []string) a3.Provider {
	for i, arg := range args {
		if arg == "--provider" && i+1 < len(args) {
			return a3.Provider(args[i+1])
		}
		if provider, ok := strings.CutPrefix(arg, "--provider="); ok {
			return a3.Provider(provider)
		}
	}
	return ""
}

func extractProviderPrefixedArgs(args []string, selected a3.Provider) ([]string, []string, error) {
	parseArgs := make([]string, 0, len(args))
	extraArgs := []string{}
	for i := 0; i < len(args); i++ {
		provider, nativeArg, name, flagName, hasValue := providerNativeArg(args[i])
		if provider == "" {
			parseArgs = append(parseArgs, args[i])
			continue
		}
		if selected != provider {
			return nil, nil, fmt.Errorf("%s requires --provider %s", flagName, provider)
		}
		if provider == a3.Codex {
			return nil, nil, fmt.Errorf("unsupported Codex app-server option %q", flagName)
		}
		if provider == a3.Pi && (name == "mode" || name == "print") {
			return nil, nil, fmt.Errorf("%s is managed by a3 and cannot be set", flagName)
		}
		extraArgs = append(extraArgs, nativeArg)
		if hasValue || i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
			continue
		}
		// The next token is a candidate value. Consume it when a3 knows the
		// flag takes a separate value, or when a later token remains to serve
		// as the positional prompt. Otherwise reserve the final token as the
		// prompt so an unrecognized boolean flag does not swallow it; the
		// --provider-flag=value form forces a value for an unlisted flag.
		if !nativeFlagTakesValue(provider, name) && i+2 >= len(args) {
			continue
		}
		extraArgs = append(extraArgs, args[i+1])
		i++
	}
	return parseArgs, extraArgs, nil
}

func providerNativeArg(arg string) (provider a3.Provider, nativeArg, name, flagName string, hasValue bool) {
	flagPart, value, hasValue := strings.Cut(arg, "=")
	for _, provider := range []a3.Provider{
		a3.Claude,
		a3.Codex,
		a3.Gemini,
		a3.CursorSDK, // Match the longer prefix before cursor.
		a3.Cursor,
		a3.Qwen,
		a3.Opencode,
		a3.Pi,
		a3.GrafanaAssistant,
		a3.Antigravity,
	} {
		prefix := "--" + string(provider) + "-"
		if name, ok := strings.CutPrefix(flagPart, prefix); ok && name != "" {
			nativeArg := "--" + name
			if hasValue {
				nativeArg += "=" + value
			}
			return provider, nativeArg, name, flagPart, hasValue
		}
	}
	return "", "", "", "", false
}

// providerValueFlags lists native flags a3 knows take a separate value. For
// these, a following non-flag token is consumed as the value even when it is
// the final argument and no positional prompt follows. Flags not listed here
// fall back to a conservative rule that reserves the final token as the
// positional prompt, so an unrecognized boolean flag does not swallow it.
var providerValueFlags = map[a3.Provider]map[string]bool{
	a3.Antigravity: {"model": true},
	a3.Claude:      {"model": true},
	a3.Codex:       {"model": true},
	a3.Gemini:      {"model": true},
	a3.Cursor:      {"model": true, "api-key": true, "endpoint": true, "resume": true},
	a3.Qwen:        {"model": true},
	a3.Opencode:    {"model": true},
	a3.GrafanaAssistant: {
		"agent-id":   true,
		"config":     true,
		"context":    true,
		"context-id": true,
		"timeout":    true,
	},
	a3.Pi: {
		"api-key":              true,
		"append-system-prompt": true,
		"exclude-tools":        true,
		"export":               true,
		"extension":            true,
		"fork":                 true,
		"mode":                 true,
		"model":                true,
		"models":               true,
		"name":                 true,
		"prompt-template":      true,
		"provider":             true,
		"session":              true,
		"session-dir":          true,
		"session-id":           true,
		"skill":                true,
		"system-prompt":        true,
		"theme":                true,
		"thinking":             true,
		"tools":                true,
	},
}

// nativeFlagTakesValue reports whether the provider's native flag is known to
// take a separate value token.
func nativeFlagTakesValue(provider a3.Provider, name string) bool {
	return providerValueFlags[provider][name]
}

func usage(w io.Writer) {
	fmt.Fprintln(w, strings.TrimSpace(`usage:
  a3 ask --provider claude|codex|gemini|cursor|qwen|opencode|pi|grafana-assistant|antigravity|cursor-sdk|testecho [--continuation continuation] [--workdir dir] [--no-stream-output] [--raw] [--prompt-file path|-] "prompt"
  a3 run --provider claude|codex|gemini|cursor|qwen|opencode|pi|grafana-assistant|antigravity|cursor-sdk|testecho [--continuation continuation] [--workdir dir] [--prompt-file path] ["prompt"]
  a3 ask --provider cursor-sdk [--cursor-sdk-sandbox default|on|off] "prompt"
  a3 ask --provider codex --codex-model model [--codex-sandbox read-only|workspace-write|danger-full-access] "prompt"
  a3 run --provider claude --claude-<native-flag> [value] ["prompt"]
  a3 ask --provider gemini --gemini-<native-flag> [value] "prompt"
  a3 ask --provider cursor --cursor-<native-flag> [value] "prompt"
  a3 ask --provider qwen --qwen-<native-flag> [value] "prompt"
  a3 ask --provider pi --pi-<native-flag> [value] "prompt"
  a3 ask --provider grafana-assistant --grafana-assistant-<native-flag> [value] "prompt"
  a3 ask --provider claude --o11y-endpoint endpoint [--o11y-tag key=value] "prompt"
  a3 providers
  a3 version
  a3 --version`))
}
