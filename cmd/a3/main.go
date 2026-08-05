package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/grafana/a3"
	"github.com/grafana/a3/pkg/a3log"
	"github.com/grafana/a3/pkg/instrumentation"
	grafanainstrumentation "github.com/grafana/a3/pkg/instrumentation/grafana"
	"gopkg.in/yaml.v3"
)

// version may be set at link time with -ldflags "-X main.version=...".
// Release builds installed from a module version use Go build metadata instead.
var version string

const conversationLifecycleLogFile = "a3-conversation-lifecycle.jsonl"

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
	stateDir    string
	testEchoBin string
	color       bool
	newClient   func(...a3.Option) (*a3.Client, func() error)
}

func runConfigFromEnv() (runConfig, error) {
	return runConfig{
		stateDir:    os.Getenv("A3_STATE_DIR"),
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

	stateDir := cfg.stateDir
	eventTap := newCLIConversationEventTap()
	newClient := cfg.newClient
	if newClient == nil {
		newClient = func(opts ...a3.Option) (*a3.Client, func() error) {
			client := a3.New(opts...)
			return client, client.Close
		}
	}
	client, cleanup := newClient(
		a3.WithStateDir(stateDir),
		a3.WithConversationHooks(eventTap.Hooks),
		a3.WithConversationHooks(newCLIConversationLifecycleLogHooks(stderr)),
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
	case "task":
		return runTask(ctx, client, eventTap, args[1:], stdout, stderr, cfg)
	case "providers":
		return runProviders(ctx, args[1:], stdout, stderr)
	case "conversations":
		return runConversations(stateDir, stdout, stderr)
	case "stop":
		return runStop(stateDir, args[1:], stderr)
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
		printOutputLogPaths(stderr, result)
		if result.ExitCode > 0 {
			return result.ExitCode
		}
		return 1
	}
	if !flags.streamOutput {
		fmt.Fprint(stdout, resultDisplay(result, flags.rawOutput))
	}
	printOutputLogPaths(stderr, result)
	return result.ExitCode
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
			printOutputLogPaths(stderr, done.result)
			if done.result.ExitCode > 0 {
				return done.result.ExitCode
			}
			return 1
		}
		fmt.Fprint(stdout, resultDisplay(done.result, raw))
		printOutputLogPaths(stderr, done.result)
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

func runTask(ctx context.Context, client *a3.Client, eventTap *cliConversationEventTap, args []string, stdout, stderr io.Writer, cfg runConfig) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "task requires subcommand run")
		return 2
	}
	switch args[0] {
	case "run":
		return runTaskRun(ctx, client, eventTap, args[1:], stdout, stderr, cfg)
	default:
		fmt.Fprintf(stderr, "unknown task command %q\n", args[0])
		return 2
	}
}

func runTaskRun(ctx context.Context, client *a3.Client, eventTap *cliConversationEventTap, args []string, stdout, stderr io.Writer, cfg runConfig) int {
	fs := flag.NewFlagSet("task run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var outputLogDir string
	var streamOutput bool
	var rawOutput bool
	fs.StringVar(&outputLogDir, "output-log-dir", "", "fallback output log directory when the task file omits output_log_dir")
	registerStreamOutputFlags(fs, &streamOutput, &rawOutput)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(stderr, "task run requires exactly one task file")
		return 2
	}

	req, err := loadTaskFileRequest(fs.Arg(0), a3.TaskFileDefaults{
		OutputLogDir: outputLogDir,
	})
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if req.Provider == a3.TestEcho {
		req.CommandPath = cfg.testEchoBin
	}

	result, err := clientAsk(ctx, client, eventTap, req, stdout, stderr, streamOutput, rawOutput, cfg.color)
	if err != nil {
		if !streamOutput {
			fmt.Fprint(stderr, result.Stderr)
		}
		fmt.Fprintln(stderr, err)
		printOutputLogPaths(stderr, result)
		if result.ExitCode > 0 {
			return result.ExitCode
		}
		return 1
	}
	if !streamOutput {
		fmt.Fprint(stdout, resultDisplay(result, rawOutput))
	}
	printOutputLogPaths(stderr, result)
	return result.ExitCode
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

type cliConversationLifecycleLogHooks struct {
	stderr io.Writer
}

type cliConversationLifecycleLogKey struct{}

type cliConversationLifecycleLog struct {
	hooks a3.ConversationHooks
	file  *os.File
}

func newCLIConversationLifecycleLogHooks(stderr io.Writer) a3.ConversationHooks {
	hooks := cliConversationLifecycleLogHooks{stderr: stderr}
	return hooks.call
}

func (h cliConversationLifecycleLogHooks) call(ctx context.Context, event a3.ConversationLifecycleEvent) context.Context {
	switch event.Kind {
	case a3.ConversationLifecycleStarted:
		return h.started(ctx, event)
	case a3.ConversationLifecycleActivity:
		return h.activity(ctx, event)
	case a3.ConversationLifecycleFinished:
		return h.finished(ctx, event)
	}
	return ctx
}

func (h cliConversationLifecycleLogHooks) started(ctx context.Context, event a3.ConversationLifecycleEvent) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	info := event.Started
	if info.OutputLogDir == "" {
		return ctx
	}
	if err := os.MkdirAll(info.OutputLogDir, 0o700); err != nil {
		h.warn("create lifecycle log dir: %v", err)
		return ctx
	}
	path := filepath.Join(info.OutputLogDir, conversationLifecycleLogFile)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		h.warn("create lifecycle log: %v", err)
		return ctx
	}
	log := &cliConversationLifecycleLog{
		hooks: a3log.NewConversationHooks(slog.New(slog.NewJSONHandler(file, nil))),
		file:  file,
	}
	hooksCtx := log.hooks(ctx, event)
	return context.WithValue(hooksCtx, cliConversationLifecycleLogKey{}, log)
}

func (h cliConversationLifecycleLogHooks) activity(ctx context.Context, event a3.ConversationLifecycleEvent) context.Context {
	log, ok := cliConversationLifecycleLogFromContext(ctx)
	if !ok {
		return ctx
	}
	return log.hooks(ctx, event)
}

func (h cliConversationLifecycleLogHooks) finished(ctx context.Context, event a3.ConversationLifecycleEvent) context.Context {
	log, ok := cliConversationLifecycleLogFromContext(ctx)
	if !ok {
		return ctx
	}
	defer func() {
		if err := log.file.Close(); err != nil {
			h.warn("close lifecycle log: %v", err)
		}
	}()
	return log.hooks(ctx, event)
}

func (h cliConversationLifecycleLogHooks) warn(format string, args ...any) {
	if h.stderr == nil {
		return
	}
	fmt.Fprintf(h.stderr, format+"\n", args...)
}

func cliConversationLifecycleLogFromContext(ctx context.Context) (*cliConversationLifecycleLog, bool) {
	if ctx == nil {
		return nil, false
	}
	log, ok := ctx.Value(cliConversationLifecycleLogKey{}).(*cliConversationLifecycleLog)
	return log, ok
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
	eventsDone := make(chan struct{})
	go func() {
		defer close(eventsDone)
		if flags.rawOutput {
			for event := range eventTap.Subscribe(run.ID()) {
				switch event.Type {
				case a3.EventStdout:
					renderer.Line(event)
				case a3.EventStderr:
					fmt.Fprintln(stderr, event.Data)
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

	inputCtx, cancelInput := context.WithCancel(ctx)
	defer cancelInput()
	go forwardInput(inputCtx, stdin, run)

	waitDone := make(chan struct{})
	handleInteractiveSignals(run, waitDone, cancelInput)

	result, err := run.Wait(context.Background())
	close(waitDone)
	cancelInput()
	eventTap.Close(run.ID())
	<-eventsDone
	if err != nil {
		fmt.Fprintln(stderr, err)
		printOutputLogPaths(stderr, result)
		if result.ExitCode > 0 {
			return result.ExitCode
		}
		return 1
	}
	printOutputLogPaths(stderr, result)
	return result.ExitCode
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

func runConversations(stateDir string, stdout, stderr io.Writer) int {
	runs, err := a3.ListConversations(stateDir)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintln(stdout, "CONVERSATION ID\tPROVIDER\tWORKDIR\tSTARTED\tUPDATED\tPID\tPGID\tSTATUS\tREFS")
	for _, run := range runs {
		fmt.Fprintf(stdout, "%s\t%s\t%s\t%s\t%s\t%d\t%d\t%s\t%s\n",
			run.ID, run.Provider, run.Workdir,
			run.StartedAt.Format(time.RFC3339), run.UpdatedAt.Format(time.RFC3339),
			run.PID, run.PGID, run.Status, run.ConversationRefs)
	}
	return 0
}

func runStop(stateDir string, args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("stop", flag.ContinueOnError)
	fs.SetOutput(stderr)
	force := fs.Bool("force", false, "force the provider process to stop")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(stderr, "stop requires a conversation id")
		return 2
	}
	if err := a3.StopConversation(stateDir, fs.Arg(0), *force); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

type requestFlagValues struct {
	provider         string
	model            string
	sandbox          string
	conversationRefs string
	workdir          string
	mode             string
	logOutput        bool
	streamOutput     bool
	rawOutput        bool
	outputLogDir     string
	promptFiles      []string
	extraArgs        []string
	testEchoBin      string
	o11y             bool
	o11yBackend      string
	o11yTags         []string
}

func requestFlags(fs *flag.FlagSet, cfg runConfig) *requestFlagValues {
	workdir, err := os.Getwd()
	if err != nil {
		workdir = ""
	}
	values := &requestFlagValues{workdir: workdir, testEchoBin: cfg.testEchoBin}
	fs.StringVar(&values.provider, "provider", "", "provider")
	fs.StringVar(&values.conversationRefs, "conversation-refs", "", "encoded provider continuation references")
	fs.StringVar(&values.workdir, "workdir", workdir, "working directory")
	fs.StringVar(&values.mode, "testecho-mode", "", "test echo mode")
	fs.BoolVar(&values.o11y, "o11y", false, "wrap the provider CLI with an agent o11y launcher")
	fs.StringVar(&values.o11yBackend, "o11y-backend", "", "o11y backend to use when --o11y is set (default: grafana_agent)")
	fs.Var(stringListFlag{values: &values.o11yTags}, "o11y-tag", "key=value tag forwarded to the o11y launcher; repeat for multiple tags")
	fs.BoolVar(&values.logOutput, "log-output", false, "write provider stdout and stderr logs under /tmp")
	registerStreamOutputFlags(fs, &values.streamOutput, &values.rawOutput)
	fs.StringVar(&values.outputLogDir, "output-log-dir", "", "write provider stdout and stderr logs to this directory")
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
	extraArgs := append([]string(nil), v.extraArgs...)
	if v.provider == string(a3.TestEcho) && v.mode != "" {
		extraArgs = append([]string{v.mode}, extraArgs...)
	}
	instrumenter, err := o11yInstrumenter(v.o11y, a3.Provider(v.provider), v.o11yBackend, splitO11yTags(v.o11yTags))
	if err != nil {
		return a3.Request{}, err
	}
	req := a3.Request{
		Provider:         a3.Provider(v.provider),
		Model:            v.model,
		Sandbox:          a3.Sandbox(v.sandbox),
		ConversationRefs: a3.ConversationRefs(v.conversationRefs),
		Workdir:          v.workdir,
		ExtraArgs:        extraArgs,
		Instrumenter:     instrumenter,
	}
	if v.outputLogDir != "" {
		req.OutputLogDir = v.outputLogDir
	} else if v.logOutput {
		req.OutputLogDir = defaultOutputLogDir()
	}
	if req.Provider == a3.TestEcho {
		req.CommandPath = v.testEchoBin
	}
	return req, nil
}

func o11yInstrumenter(enabled bool, provider a3.Provider, backend string, tags []string) (instrumentation.Instrumenter, error) {
	if !enabled {
		if len(tags) > 0 {
			return nil, fmt.Errorf("o11y tags require o11y wrapping")
		}
		return nil, nil
	}
	backend = strings.TrimSpace(backend)
	if backend != "" && backend != "grafana_agent" {
		return nil, fmt.Errorf("unknown o11y backend: %s", backend)
	}
	return grafanainstrumentation.New(grafanainstrumentation.Config{
		Agent: string(provider),
		Tags:  tags,
	}), nil
}

type taskFileO11y struct {
	Enabled bool     `yaml:"o11y"`
	Backend string   `yaml:"o11y_backend"`
	Tags    []string `yaml:"o11y_tags"`
}

func loadTaskFileRequest(path string, defaults a3.TaskFileDefaults) (a3.Request, error) {
	req, err := a3.LoadTaskFileWithDefaults(path, defaults)
	if err != nil {
		return a3.Request{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return a3.Request{}, fmt.Errorf("read task file %s instrumentation: %w", path, err)
	}
	var config taskFileO11y
	if err := yaml.Unmarshal(data, &config); err != nil {
		return a3.Request{}, fmt.Errorf("parse task file %s instrumentation: %w", path, err)
	}
	req.Instrumenter, err = o11yInstrumenter(config.Enabled, req.Provider, config.Backend, config.Tags)
	if err != nil {
		return a3.Request{}, fmt.Errorf("task file %s: %w", path, err)
	}
	return req, nil
}

func extractManagedRequestArgs(args []string, selected a3.Provider) ([]string, string, string, error) {
	parseArgs := make([]string, 0, len(args))
	var model, sandbox string
	for i := 0; i < len(args); i++ {
		provider, _, name, flagName, hasValue := providerNativeArg(args[i])
		managed := name == "model" || provider == a3.Codex && name == "sandbox"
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

// splitO11yTags parses repeatable --o11y-tag values into trimmed key=value
// entries, accepting comma-separated values as a migration convenience.
// Format validation is left to a3 request validation so the error surfaces
// with the rest of the run setup.
func splitO11yTags(raw []string) []string {
	var tags []string
	for _, value := range raw {
		for _, part := range strings.Split(value, ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				tags = append(tags, trimmed)
			}
		}
	}
	return tags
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

func defaultOutputLogDir() string {
	return filepath.Join(os.TempDir(), "a3-output-logs")
}

func printOutputLogPaths(w io.Writer, result a3.Result) {
	if len(result.OutputLogPaths) == 0 {
		return
	}
	streams := make([]string, 0, len(result.OutputLogPaths))
	for stream := range result.OutputLogPaths {
		streams = append(streams, stream)
	}
	sort.Strings(streams)

	// The logs share one directory, so print it once and list each stream's
	// file beneath it instead of repeating the full path on every line.
	dir, shared := commonLogDir(result.OutputLogPaths)
	if !shared {
		for _, stream := range streams {
			fmt.Fprintf(w, "output log %s: %s\n", stream, result.OutputLogPaths[stream])
		}
		return
	}

	fmt.Fprintf(w, "output logs in %s:\n", dir)
	for _, stream := range streams {
		fmt.Fprintf(w, "  %s: %s\n", stream, filepath.Base(result.OutputLogPaths[stream]))
	}
}

// commonLogDir returns the directory shared by every path. It reports false
// when the paths live in different directories, so callers can fall back to
// printing each path in full.
func commonLogDir(paths map[string]string) (string, bool) {
	var dir string
	first := true
	for _, path := range paths {
		d := filepath.Dir(path)
		if first {
			dir = d
			first = false
			continue
		}
		if d != dir {
			return "", false
		}
	}
	return dir, true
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
	for _, provider := range []a3.Provider{a3.Claude, a3.Codex, a3.Gemini, a3.Cursor, a3.Qwen, a3.Opencode, a3.Pi} {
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
	a3.Claude:   {"model": true},
	a3.Codex:    {"model": true},
	a3.Gemini:   {"model": true},
	a3.Cursor:   {"model": true, "api-key": true, "endpoint": true, "resume": true},
	a3.Qwen:     {"model": true},
	a3.Opencode: {"model": true},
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

func forwardInput(ctx context.Context, stdin io.Reader, run *a3.Conversation) {
	input := run.Input()
	sc := bufio.NewScanner(stdin)
	for sc.Scan() {
		select {
		case <-ctx.Done():
			return
		default:
		}
		if _, err := io.WriteString(input, sc.Text()); err != nil {
			return
		}
	}
	if err := input.Close(); err != nil {
		return
	}
}

func usage(w io.Writer) {
	fmt.Fprintln(w, strings.TrimSpace(`usage:
  a3 ask --provider claude|codex|gemini|cursor|qwen|opencode|pi|testecho [--conversation-refs refs] [--workdir dir] [--log-output|--output-log-dir dir] [--no-stream-output] [--raw] [--prompt-file path|-] "prompt"
  a3 run --provider claude|codex|gemini|cursor|qwen|opencode|pi|testecho [--conversation-refs refs] [--workdir dir] [--log-output|--output-log-dir dir] [--prompt-file path] ["prompt"]
  a3 task run [--output-log-dir dir] [--no-stream-output] [--raw] <task-file>
  a3 ask --provider codex --codex-model model [--codex-sandbox read-only|workspace-write|danger-full-access] "prompt"
  a3 run --provider claude --claude-<native-flag> [value] ["prompt"]
  a3 ask --provider gemini --gemini-<native-flag> [value] "prompt"
  a3 ask --provider cursor --cursor-<native-flag> [value] "prompt"
  a3 ask --provider qwen --qwen-<native-flag> [value] "prompt"
  a3 ask --provider pi --pi-<native-flag> [value] "prompt"
  a3 ask --provider claude --o11y [--o11y-tag key=value] "prompt"
  a3 providers
  a3 conversations
  a3 stop <conversation-id> [--force]
  a3 version
  a3 --version`))
}
