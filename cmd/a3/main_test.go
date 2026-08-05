// Test overview:
//
// System under test: the a3 command-line interface and its request construction for provider-backed runs.
// These tests exercise ask, run, task, providers, conversations, stop, version, prompt-file, flag parsing, streaming, and output-log behavior.
// The suite protects the user-facing CLI contract and provider passthrough semantics.

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/grafana/a3"
	"github.com/grafana/a3/pkg/mockproc"
	"github.com/grafana/a3/pkg/proc"
)

func TestCLIAskTestEcho(t *testing.T) {
	t.Parallel()
	bin := buildTestEcho(t)
	cfg := runConfig{stateDir: t.TempDir(), testEchoBin: bin}
	var stdout, stderr bytes.Buffer
	code := runWithConfig([]string{"ask", "--provider", "testecho", "hello"}, &stdout, &stderr, strings.NewReader(""), cfg)
	if code != 0 {
		t.Fatalf("code = %d, stderr = %q", code, stderr.String())
	}
	if stdout.String() != "> hello\necho: hello\n" {
		t.Fatalf("stdout = %q", stdout.String())
	}
}

func TestCLIAskStreamingReturnsWhenProviderFailsToStart(t *testing.T) {
	t.Parallel()

	stateDir := t.TempDir()
	missingBin := filepath.Join(t.TempDir(), "missing-a3-testecho")
	var stdout, stderr bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- runWithConfig(
			[]string{"ask", "--provider", "testecho", "hello"},
			&stdout,
			&stderr,
			strings.NewReader(""),
			runConfig{
				stateDir:    stateDir,
				testEchoBin: missingBin,
			},
		)
	}()

	select {
	case code := <-done:
		if code != 1 {
			t.Fatalf("code = %d, want 1; stdout = %q stderr = %q", code, stdout.String(), stderr.String())
		}
		if !strings.Contains(stderr.String(), "missing-a3-testecho") {
			t.Fatalf("stderr = %q, want startup failure", stderr.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("streaming ask hung after provider startup failure")
	}
}

func TestCLIAskColorWiring(t *testing.T) {
	t.Parallel()
	bin := buildTestEcho(t)
	cfg := runConfig{stateDir: t.TempDir(), testEchoBin: bin, color: true}
	var stdout, stderr bytes.Buffer
	code := runWithConfig([]string{"ask", "--provider", "testecho", "hello"}, &stdout, &stderr, strings.NewReader(""), cfg)
	if code != 0 {
		t.Fatalf("code = %d, stderr = %q", code, stderr.String())
	}
	// With colour enabled the prompt marker is muted with ANSI codes.
	if want := "\x1b[2m> \x1b[0mhello\n"; !strings.HasPrefix(stdout.String(), want) {
		t.Fatalf("stdout = %q, want prefix %q", stdout.String(), want)
	}
}

func TestCLIAskReadsPromptFile(t *testing.T) {
	t.Parallel()

	bin := buildTestEcho(t)
	promptFile := filepath.Join(t.TempDir(), "prompt.txt")
	if err := os.WriteFile(promptFile, []byte("hello from file\nsecond line\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	code := runWithConfig(
		[]string{"ask", "--provider", "testecho", "--prompt-file", promptFile},
		&stdout,
		&stderr,
		strings.NewReader(""),
		runConfig{stateDir: t.TempDir(), testEchoBin: bin},
	)
	if code != 0 {
		t.Fatalf("code = %d, stderr = %q", code, stderr.String())
	}
	if stdout.String() != "> hello from file second line\necho: hello from file\necho: second line\n" {
		t.Fatalf("stdout = %q", stdout.String())
	}
}

func TestCLIAskBatchesMultiplePromptFiles(t *testing.T) {
	t.Parallel()

	bin := buildTestEcho(t)
	dir := t.TempDir()
	first := filepath.Join(dir, "first.txt")
	second := filepath.Join(dir, "second.txt")
	if err := os.WriteFile(first, []byte("first prompt\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(second, []byte("second prompt\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	stateDir := t.TempDir()
	conversation := a3.EncodeConversationRefs(map[string]string{"testecho": "old-session"})
	var stdout, stderr bytes.Buffer
	code := runWithConfig(
		[]string{
			"ask",
			"--provider", "testecho",
			"--conversation-refs", conversation.String(),
			"--no-stream-output",
			"--prompt-file", first,
			"--prompt-file", second,
		},
		&stdout,
		&stderr,
		strings.NewReader(""),
		runConfig{stateDir: stateDir, testEchoBin: bin},
	)
	if code != 0 {
		t.Fatalf("code = %d, stderr = %q", code, stderr.String())
	}
	gotLines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	sort.Strings(gotLines)
	wantLines := []string{"echo: first prompt", "echo: second prompt"}
	if !reflect.DeepEqual(gotLines, wantLines) {
		t.Fatalf("stdout lines = %#v, want %#v in any order\nstdout: %q", gotLines, wantLines, stdout.String())
	}

	runs, err := a3.ListConversations(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 2 {
		t.Fatalf("len(runs) = %d, want 2", len(runs))
	}
	for _, run := range runs {
		if run.ConversationRefs != conversation {
			t.Fatalf("run %s Conversation = %q, want preserved %q", run.ID, run.ConversationRefs, conversation)
		}
	}
}

func TestRunAskBatchLimitsConcurrentPromptFiles(t *testing.T) {
	t.Parallel()

	starter := &recordingPromptStarter{}
	prompts := []promptValue{
		{Source: "one.md", Text: "one"},
		{Source: "two.md", Text: "two"},
		{Source: "three.md", Text: "three"},
		{Source: "four.md", Text: "four"},
		{Source: "five.md", Text: "five"},
	}

	var stdout, stderr bytes.Buffer
	code := runAskBatchConversations(context.Background(), starter, a3.Request{Provider: a3.Codex}, prompts, &stdout, &stderr, false)
	if code != 0 {
		t.Fatalf("code = %d, stderr = %q", code, stderr.String())
	}
	got := strings.Fields(strings.TrimSpace(strings.ReplaceAll(stdout.String(), "out ", "")))
	want := []string{"five", "four", "one", "three", "two"}
	sort.Strings(got)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("stdout prompts = %#v, want %#v in any order\nstdout: %q", got, want, stdout.String())
	}
	if starter.maxSeen > cliBatchConcurrency {
		t.Fatalf("max outstanding = %d, want <= %d", starter.maxSeen, cliBatchConcurrency)
	}
}

func TestRunAskBatchPrintsPromptFilesAsTheyFinish(t *testing.T) {
	t.Parallel()

	starter := newManualPromptStarter()
	prompts := []promptValue{
		{Source: "one.md", Text: "one"},
		{Source: "two.md", Text: "two"},
		{Source: "three.md", Text: "three"},
		{Source: "four.md", Text: "four"},
	}

	stdout := newStreamCapture()
	var stderr bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- runAskBatchConversations(context.Background(), starter, a3.Request{Provider: a3.Codex}, prompts, stdout, &stderr, false)
	}()

	first := starter.nextProcess(t)
	second := starter.nextProcess(t)
	third := starter.nextProcess(t)
	select {
	case process := <-starter.processes:
		t.Fatalf("fourth process started before a batch slot freed: %#v", process)
	case <-time.After(25 * time.Millisecond):
	}

	second.finish(a3.Result{Output: "out two\n"}, nil)
	if got := stdout.nextLine(t); got != "out two" {
		t.Fatalf("first output line = %q, want out two", got)
	}
	fourth := starter.nextProcess(t)

	first.finish(a3.Result{Output: "out one\n"}, nil)
	if got := stdout.nextLine(t); got != "out one" {
		t.Fatalf("second output line = %q, want out one", got)
	}

	third.finish(a3.Result{Output: "out three\n"}, nil)
	if got := stdout.nextLine(t); got != "out three" {
		t.Fatalf("third output line = %q, want out three", got)
	}

	fourth.finish(a3.Result{Output: "out four\n"}, nil)
	if got := stdout.nextLine(t); got != "out four" {
		t.Fatalf("fourth output line = %q, want out four", got)
	}

	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("code = %d, stderr = %q", code, stderr.String())
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for batch run")
	}
}

func TestRunAskBatchPrintsNormalizedProviderMessages(t *testing.T) {
	t.Parallel()

	starter := newManualPromptStarter()
	stdout := newStreamCapture()
	var stderr bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- runAskBatchConversations(context.Background(), starter, a3.Request{Provider: a3.Gemini}, []promptValue{{Source: "one.md", Text: "one"}}, stdout, &stderr, false)
	}()

	process := starter.nextProcess(t)
	process.finish(a3.Result{
		Message: "friendly answer\n",
		Output:  `{"type":"message","role":"assistant","content":"friendly answer","delta":true}` + "\n",
	}, nil)
	if got := stdout.nextLine(t); got != "friendly answer" {
		t.Fatalf("stdout = %q, want normalized assistant text", got)
	}
	if code := <-done; code != 0 {
		t.Fatalf("code = %d, stderr = %q", code, stderr.String())
	}
}

func TestCLIAskReadsPromptFileFromStdin(t *testing.T) {
	t.Parallel()

	bin := buildTestEcho(t)
	var stdout, stderr bytes.Buffer
	code := runWithConfig(
		[]string{"ask", "--provider", "testecho", "--prompt-file", "-"},
		&stdout,
		&stderr,
		strings.NewReader("hello from stdin\n"),
		runConfig{stateDir: t.TempDir(), testEchoBin: bin},
	)
	if code != 0 {
		t.Fatalf("code = %d, stderr = %q", code, stderr.String())
	}
	if stdout.String() != "> hello from stdin\necho: hello from stdin\n" {
		t.Fatalf("stdout = %q", stdout.String())
	}
}

func TestCLIRunSupportsPiRPCMultiTurn(t *testing.T) {
	piRPC := buildTestEcho(t)
	t.Setenv("A3_PI_BIN", piRPC)
	var stdout, stderr bytes.Buffer
	code := runWithConfig(
		[]string{"run", "--provider", "pi", "first"},
		&stdout,
		&stderr,
		strings.NewReader("second\n"),
		runConfig{stateDir: t.TempDir()},
	)
	if code != 0 {
		t.Fatalf("code = %d, stderr = %q", code, stderr.String())
	}
	if stdout.String() != "rpc: first\nrpc: second\n" {
		t.Fatalf("stdout = %q", stdout.String())
	}
}

func TestCLIRunReadsPromptFile(t *testing.T) {
	bin := buildTestEcho(t)

	promptFile := filepath.Join(t.TempDir(), "prompt.txt")
	if err := os.WriteFile(promptFile, []byte("run prompt from file\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	code := runWithConfig(
		[]string{"run", "--provider", "testecho", "--prompt-file", promptFile},
		&stdout,
		&stderr,
		strings.NewReader(""),
		runConfig{stateDir: t.TempDir(), testEchoBin: bin},
	)
	if code != 0 {
		t.Fatalf("code = %d, stdout = %q stderr = %q", code, stdout.String(), stderr.String())
	}
}

func TestCLIVersion(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		args []string
	}{
		{name: "flag", args: []string{"--version"}},
		{name: "command", args: []string{"version"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer
			code := runWithConfig(tt.args, &stdout, &stderr, strings.NewReader(""), runConfig{stateDir: filepath.Join(t.TempDir(), "missing", "state")})
			if code != 0 {
				t.Fatalf("code = %d, stderr = %q", code, stderr.String())
			}
			if stdout.String() != "a3 version devel\n" {
				t.Fatalf("stdout = %q", stdout.String())
			}
			if stderr.String() != "" {
				t.Fatalf("stderr = %q", stderr.String())
			}
		})
	}
}

func TestCLITopLevelHelp(t *testing.T) {
	t.Parallel()

	for _, arg := range []string{"--help", "-h"} {
		t.Run(arg, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer
			code := runWithConfig([]string{arg}, &stdout, &stderr, strings.NewReader(""), runConfig{
				newClient: func(...a3.Option) (*a3.Client, func() error) {
					t.Fatal("top-level help created an A3 client")
					return nil, nil
				},
			})
			if code != 0 {
				t.Fatalf("code = %d, want 0; stderr = %q", code, stderr.String())
			}
			if !strings.HasPrefix(stdout.String(), "usage:\n") {
				t.Fatalf("stdout = %q, want top-level usage", stdout.String())
			}
			if stderr.String() != "" {
				t.Fatalf("stderr = %q, want empty", stderr.String())
			}
		})
	}
}

func TestResolveVersion(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		override string
		info     *debug.BuildInfo
		infoOK   bool
		want     string
	}{
		{
			name:   "tagged module",
			info:   &debug.BuildInfo{Main: debug.Module{Version: "v0.2.1"}},
			infoOK: true,
			want:   "v0.2.1",
		},
		{
			name:     "linker override",
			override: "9.8.7-test",
			info:     &debug.BuildInfo{Main: debug.Module{Version: "v0.2.1"}},
			infoOK:   true,
			want:     "9.8.7-test",
		},
		{
			name:   "local build",
			info:   &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}},
			infoOK: true,
			want:   "devel",
		},
		{
			name: "missing build info",
			want: "devel",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := resolveVersion(tt.override, tt.info, tt.infoOK); got != tt.want {
				t.Fatalf("resolveVersion() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCLIVersionUsesPackageVariable(t *testing.T) {
	oldVersion := version
	version = "9.8.7-test"
	t.Cleanup(func() {
		version = oldVersion
	})

	var stdout, stderr bytes.Buffer
	code := run([]string{"--version"}, &stdout, &stderr, strings.NewReader(""))
	if code != 0 {
		t.Fatalf("code = %d, stderr = %q", code, stderr.String())
	}
	if stdout.String() != "a3 version 9.8.7-test\n" {
		t.Fatalf("stdout = %q", stdout.String())
	}
	if stderr.String() != "" {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestRunWithConfigReportsCleanupFailure(t *testing.T) {
	t.Parallel()

	cleanupErr := errors.New("close conversation hooks")
	cfg := runConfig{
		stateDir: t.TempDir(),
		newClient: func(...a3.Option) (*a3.Client, func() error) {
			return &a3.Client{}, func() error { return cleanupErr }
		},
	}
	var stdout, stderr bytes.Buffer
	code := runWithConfig([]string{"conversations"}, &stdout, &stderr, strings.NewReader(""), cfg)
	if code != 1 {
		t.Fatalf("code = %d, want 1; stderr = %q", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "cleanup a3 client: close conversation hooks") {
		t.Fatalf("stderr = %q, want cleanup error", stderr.String())
	}
}

func TestRunWithConfigCleanupFailureDoesNotMaskCommandFailure(t *testing.T) {
	t.Parallel()

	cleanupErr := errors.New("close conversation hooks")
	cfg := runConfig{
		stateDir: t.TempDir(),
		newClient: func(...a3.Option) (*a3.Client, func() error) {
			return &a3.Client{}, func() error { return cleanupErr }
		},
	}
	var stdout, stderr bytes.Buffer
	code := runWithConfig([]string{"not-a-command"}, &stdout, &stderr, strings.NewReader(""), cfg)
	if code != 2 {
		t.Fatalf("code = %d, want original command code 2; stderr = %q", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "cleanup a3 client: close conversation hooks") {
		t.Fatalf("stderr = %q, want cleanup error", stderr.String())
	}
}

func TestCLIProvidersReportsAvailableProductionProviders(t *testing.T) {
	binDir := t.TempDir()
	claudeBin := writeProviderExecutable(t, binDir, "claude")
	codexBin := writeProviderExecutable(t, t.TempDir(), "codex-custom")

	t.Setenv("PATH", binDir)
	t.Setenv("A3_CLAUDE_BIN", "")
	t.Setenv("A3_CODEX_BIN", codexBin)
	t.Setenv("A3_GEMINI_BIN", "")
	t.Setenv("A3_CURSOR_BIN", "")
	t.Setenv("A3_QWEN_BIN", "")
	t.Setenv("A3_OPENCODE_BIN", "")
	t.Setenv("A3_PI_BIN", "")

	var stdout, stderr bytes.Buffer
	code := runWithConfig([]string{"providers"}, &stdout, &stderr, strings.NewReader(""), runConfig{stateDir: t.TempDir()})
	if code != 0 {
		t.Fatalf("code = %d, stderr = %q", code, stderr.String())
	}
	want := strings.Join([]string{
		"PROVIDER\tAVAILABLE\tCOMMAND\tPATH",
		"claude\tyes\tclaude\t" + claudeBin,
		"codex\tyes\t" + codexBin + "\t" + codexBin,
		"gemini\tno\tgemini\t",
		"cursor\tno\tcursor-agent\t",
		"qwen\tno\tqwen\t",
		"opencode\tno\topencode\t",
		"pi\tno\tpi\t",
		"",
	}, "\n")
	if stdout.String() != want {
		t.Fatalf("stdout = %q, want %q", stdout.String(), want)
	}
	if strings.Contains(stdout.String(), "testecho") {
		t.Fatalf("stdout includes testecho: %q", stdout.String())
	}
	if stderr.String() != "" {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestCLIRunForwardsStdinAndStreamsStdout(t *testing.T) {
	t.Parallel()
	bin := buildTestEcho(t)
	cfg := runConfig{stateDir: t.TempDir(), testEchoBin: bin}

	var stdout, stderr bytes.Buffer
	code := runWithConfig([]string{"run", "--provider", "testecho"}, &stdout, &stderr, strings.NewReader("hello\nbye\n"), cfg)
	if code != 0 {
		t.Fatalf("code = %d, stderr = %q", code, stderr.String())
	}
	if stdout.String() != "echo: hello\necho: bye\n" {
		t.Fatalf("stdout = %q", stdout.String())
	}
	if stderr.String() != "" {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestCLIRequestWorkdir(t *testing.T) {
	bin := buildTestEcho(t)

	tests := []struct {
		name    string
		args    []string
		stdin   string
		wantDir func(t *testing.T, cwd string) string
	}{
		{
			name: "ask defaults to cwd",
			args: []string{"ask", "--provider", "testecho", "hello"},
			wantDir: func(t *testing.T, cwd string) string {
				return cwd
			},
		},
		{
			name:  "run defaults to cwd",
			args:  []string{"run", "--provider", "testecho"},
			stdin: "hello\n",
			wantDir: func(t *testing.T, cwd string) string {
				return cwd
			},
		},
		{
			name: "ask preserves explicit workdir",
			args: []string{"ask", "--provider", "testecho", "--workdir", "WORKDIR", "hello"},
			wantDir: func(t *testing.T, cwd string) string {
				return t.TempDir()
			},
		},
		{
			name:  "run preserves explicit workdir",
			args:  []string{"run", "--provider", "testecho", "--workdir", "WORKDIR"},
			stdin: "hello\n",
			wantDir: func(t *testing.T, cwd string) string {
				return t.TempDir()
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stateDir := t.TempDir()
			cfg := runConfig{stateDir: stateDir, testEchoBin: bin}
			cwd := t.TempDir()
			t.Chdir(cwd)

			wantDir := tt.wantDir(t, cwd)
			args := replaceArg(tt.args, "WORKDIR", wantDir)

			var stdout, stderr bytes.Buffer
			code := runWithConfig(args, &stdout, &stderr, strings.NewReader(tt.stdin), cfg)
			if code != 0 {
				t.Fatalf("code = %d, stderr = %q", code, stderr.String())
			}

			runs, err := a3.ListConversations(stateDir)
			if err != nil {
				t.Fatal(err)
			}
			if len(runs) != 1 {
				t.Fatalf("len(runs) = %d, want 1", len(runs))
			}
			if runs[0].Workdir != wantDir {
				t.Fatalf("Workdir = %q, want %q", runs[0].Workdir, wantDir)
			}
		})
	}
}

func TestCLIAskErrorExit(t *testing.T) {
	t.Parallel()
	bin := buildTestEcho(t)
	cfg := runConfig{stateDir: t.TempDir(), testEchoBin: bin}
	var stdout, stderr bytes.Buffer
	code := runWithConfig([]string{"ask", "--provider", "testecho", "--testecho-mode", "error", "hello"}, &stdout, &stderr, strings.NewReader(""), cfg)
	if code != 7 {
		t.Fatalf("code = %d, stdout = %q stderr = %q", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), "testecho error") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestCLIAskWritesOutputLogs(t *testing.T) {
	t.Parallel()

	bin := buildTestEcho(t)
	logDir := t.TempDir()
	cfg := runConfig{stateDir: t.TempDir(), testEchoBin: bin}
	var stdout, stderr bytes.Buffer
	code := runWithConfig([]string{"ask", "--provider", "testecho", "--output-log-dir", logDir, "hello"}, &stdout, &stderr, strings.NewReader(""), cfg)
	if code != 0 {
		t.Fatalf("code = %d, stderr = %q", code, stderr.String())
	}
	if stdout.String() != "> hello\necho: hello\n" {
		t.Fatalf("stdout = %q", stdout.String())
	}
	if !strings.Contains(stderr.String(), "output logs in "+logDir+":") ||
		!strings.Contains(stderr.String(), "  stdout: ") || !strings.Contains(stderr.String(), "  stderr: ") {
		t.Fatalf("stderr = %q, want output log paths", stderr.String())
	}

	entries, err := os.ReadDir(logDir)
	if err != nil {
		t.Fatal(err)
	}
	// Raw stdout + raw stderr logs, plus the conservative lifecycle JSONL.
	if len(entries) != 3 {
		t.Fatalf("len(entries) = %d, want 3", len(entries))
	}
	var foundStdout bool
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(logDir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(entry.Name(), "stdout") && string(data) == "echo: hello\n" {
			foundStdout = true
		}
	}
	if !foundStdout {
		t.Fatalf("stdout log not found in %v", entries)
	}
}

func TestCLIAskWritesProcessLifecycleLogWithOutputLogDir(t *testing.T) {
	t.Parallel()

	bin := buildTestEcho(t)
	logDir := t.TempDir()
	cfg := runConfig{stateDir: t.TempDir(), testEchoBin: bin}
	var stdout, stderr bytes.Buffer
	const secret = "classified-token"

	code := runWithConfig([]string{"ask", "--provider", "testecho", "--output-log-dir", logDir, secret}, &stdout, &stderr, strings.NewReader(""), cfg)
	if code != 0 {
		t.Fatalf("code = %d, stderr = %q", code, stderr.String())
	}

	data, err := os.ReadFile(filepath.Join(logDir, "a3-conversation-lifecycle.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), secret) {
		t.Fatalf("lifecycle log contains prompt or stream content: %s", data)
	}

	records := decodeCLILogRecords(t, data)
	assertCLILogRecord(t, records, "a3 conversation started", map[string]any{
		"provider": string(a3.TestEcho),
		"status":   "running",
	})
	assertCLILogRecord(t, records, "a3 conversation activity", map[string]any{
		"provider":   string(a3.TestEcho),
		"event_type": string(a3.EventStdout),
	})
	assertCLILogRecord(t, records, "a3 conversation finished", map[string]any{
		"provider":  string(a3.TestEcho),
		"status":    "succeeded",
		"exit_code": float64(0),
	})
}

func TestPrintOutputLogPaths(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		paths map[string]string
		want  string
	}{
		{
			name:  "no paths prints nothing",
			paths: nil,
			want:  "",
		},
		{
			name: "shared dir factored out once",
			paths: map[string]string{
				"stdout": ".a3-logs/20260620T080728Z-claude-pid2252-stdout.log",
				"stderr": ".a3-logs/20260620T080728Z-claude-pid2252-stderr.log",
			},
			want: "output logs in .a3-logs:\n" +
				"  stderr: 20260620T080728Z-claude-pid2252-stderr.log\n" +
				"  stdout: 20260620T080728Z-claude-pid2252-stdout.log\n",
		},
		{
			name: "single stream",
			paths: map[string]string{
				"stdout": ".a3-logs/20260620T080728Z-claude-pid2252-stdout.log",
			},
			want: "output logs in .a3-logs:\n" +
				"  stdout: 20260620T080728Z-claude-pid2252-stdout.log\n",
		},
		{
			name: "differing dirs fall back to full paths",
			paths: map[string]string{
				"stdout": "/tmp/a/out.log",
				"stderr": "/tmp/b/err.log",
			},
			want: "output log stderr: /tmp/b/err.log\n" +
				"output log stdout: /tmp/a/out.log\n",
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var buf bytes.Buffer
			printOutputLogPaths(&buf, a3.Result{OutputLogPaths: tt.paths})
			if buf.String() != tt.want {
				t.Fatalf("printOutputLogPaths() = %q, want %q", buf.String(), tt.want)
			}
		})
	}
}

func decodeCLILogRecords(t *testing.T, data []byte) []map[string]any {
	t.Helper()

	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	records := make([]map[string]any, 0, len(lines))
	for _, line := range lines {
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decode log record %q: %v", line, err)
		}
		records = append(records, record)
	}
	return records
}

func assertCLILogRecord(t *testing.T, records []map[string]any, msg string, attrs map[string]any) {
	t.Helper()

	for _, record := range records {
		if record["msg"] == msg && cliLogRecordMatches(record, attrs) {
			return
		}
	}
	t.Fatalf("record %q with attrs %#v not found in %#v", msg, attrs, records)
}

func cliLogRecordMatches(record map[string]any, attrs map[string]any) bool {
	for key, want := range attrs {
		if record[key] != want {
			return false
		}
	}
	return true
}

func TestCLIAskStreamsOutputByDefault(t *testing.T) {
	t.Parallel()

	bin := buildTestEcho(t)
	cfg := runConfig{stateDir: t.TempDir(), testEchoBin: bin}
	stdout := newStreamCapture()
	var stderr bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- runWithConfig([]string{"ask", "--provider", "testecho", "--testecho-mode", "slow", "hello"}, stdout, &stderr, strings.NewReader(""), cfg)
	}()

	// The first streamed line is the compact "> prompt" line; the provider's
	// plain-text output (slow-1) follows and confirms incremental streaming.
	select {
	case line := <-stdout.lines:
		if line == "> hello" {
			line = <-stdout.lines
		}
		if line != "slow-1" {
			t.Fatalf("first streamed provider line = %q, want slow-1", line)
		}
		select {
		case code := <-done:
			t.Fatalf("command completed before output could be observed as a stream; code = %d", code)
		default:
		}
	case code := <-done:
		t.Fatalf("command completed before streaming output; code = %d stdout = %q stderr = %q", code, stdout.String(), stderr.String())
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for streamed stdout; stderr = %q", stderr.String())
	}

	if code := <-done; code != 0 {
		t.Fatalf("code = %d, stdout = %q stderr = %q", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "slow-3\n") {
		t.Fatalf("stdout = %q, want complete output", stdout.String())
	}
}

func TestCLIAskClaudeUsesStreamingJSONByDefault(t *testing.T) {
	mockClaude, cleanup := mockproc.New("claude")
	defer cleanup()
	t.Setenv("A3_CLAUDE_BIN", mockClaude.Command)
	mockClaude.On(
		mockproc.Flags("-p", "hello"),
		mockproc.Flags("--output-format", "stream-json"),
		mockproc.Flags("--verbose"),
		mockproc.Flags("--include-partial-messages"),
	).Reply("{\"type\":\"system\",\"subtype\":\"init\"}\n")

	var stdout, stderr bytes.Buffer
	code := runWithConfig([]string{"ask", "--provider", "claude", "hello"}, &stdout, &stderr, strings.NewReader(""), runConfig{stateDir: t.TempDir()})
	if code != 0 {
		t.Fatalf("code = %d, stdout = %q stderr = %q", code, stdout.String(), stderr.String())
	}
	// By default the compact renderer prints the prompt and drops the
	// system/init line, leaving just the "> prompt" line on stdout.
	if stdout.String() != "> hello\n" {
		t.Fatalf("stdout = %q", stdout.String())
	}

	calls, err := mockClaude.Calls()
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 {
		t.Fatalf("len(calls) = %d, want 1", len(calls))
	}
	want := []string{"-p", "hello", "--output-format", "stream-json", "--verbose", "--include-partial-messages"}
	if !reflect.DeepEqual(calls[0].Args, want) {
		t.Fatalf("claude args = %#v, want %#v", calls[0].Args, want)
	}
}

func TestCLIAskRawEmitsRawJSONStream(t *testing.T) {
	mockClaude, cleanup := mockproc.New("claude")
	defer cleanup()
	t.Setenv("A3_CLAUDE_BIN", mockClaude.Command)

	reply := `{"type":"system","subtype":"init"}` + "\n" +
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"hello back"}]}}` + "\n"
	mockClaude.On(
		mockproc.Flags("-p", "hello"),
		mockproc.Flags("--output-format", "stream-json"),
	).Reply(reply)

	var stdout, stderr bytes.Buffer
	code := runWithConfig([]string{"ask", "--raw", "--provider", "claude", "hello"}, &stdout, &stderr, strings.NewReader(""), runConfig{stateDir: t.TempDir()})
	if code != 0 {
		t.Fatalf("code = %d, stdout = %q stderr = %q", code, stdout.String(), stderr.String())
	}
	// With --raw, stdout is the verbatim provider JSON stream: no compact
	// markers, no dropped lines, no prompt line.
	if stdout.String() != reply {
		t.Fatalf("stdout = %q, want raw stream %q", stdout.String(), reply)
	}
	if strings.Contains(stdout.String(), "> hello") || strings.Contains(stdout.String(), "< hello back") {
		t.Fatalf("raw mode emitted compact markers: %q", stdout.String())
	}
}

func TestCLIAskClaudeRejectsManagedOutputFormat(t *testing.T) {
	mockClaude, cleanup := mockproc.New("claude")
	defer cleanup()
	t.Setenv("A3_CLAUDE_BIN", mockClaude.Command)
	var stdout, stderr bytes.Buffer
	code := runWithConfig([]string{"ask", "--provider", "claude", "--claude-output-format", "text", "hello"}, &stdout, &stderr, strings.NewReader(""), runConfig{stateDir: t.TempDir()})
	if code == 0 || !strings.Contains(stderr.String(), `provider transport flag "--output-format" is managed by a3`) {
		t.Fatalf("code = %d, stdout = %q stderr = %q", code, stdout.String(), stderr.String())
	}

	calls, err := mockClaude.Calls()
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 0 {
		t.Fatalf("claude calls = %#v, want no provider start", calls)
	}
}

func TestCLIAskCanDisableStreaming(t *testing.T) {
	t.Parallel()

	bin := buildTestEcho(t)
	cfg := runConfig{stateDir: t.TempDir(), testEchoBin: bin}
	stdout := newStreamCapture()
	var stderr bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- runWithConfig([]string{"ask", "--no-stream-output", "--provider", "testecho", "--testecho-mode", "slow", "hello"}, stdout, &stderr, strings.NewReader(""), cfg)
	}()

	var completed bool
	var code int
	select {
	case line := <-stdout.lines:
		t.Fatalf("unexpected streamed line before completion: %q", line)
	case code = <-done:
		completed = true
		if code != 0 {
			t.Fatalf("code = %d, stdout = %q stderr = %q", code, stdout.String(), stderr.String())
		}
	case <-time.After(25 * time.Millisecond):
	}

	if !completed {
		code = <-done
	}
	if code != 0 {
		t.Fatalf("code = %d, stdout = %q stderr = %q", code, stdout.String(), stderr.String())
	}
	if stdout.String() != "slow-1\nslow-2\nslow-3\n" {
		t.Fatalf("stdout = %q", stdout.String())
	}
}

func TestCLITaskRunTestEcho(t *testing.T) {
	t.Parallel()

	bin := buildTestEcho(t)
	taskFile := writeCLITaskFile(t, `
provider: testecho
prompt: hello
`)

	var stdout, stderr bytes.Buffer
	code := runWithConfig([]string{"task", "run", taskFile}, &stdout, &stderr, strings.NewReader(""), runConfig{
		stateDir:    t.TempDir(),
		testEchoBin: bin,
	})
	if code != 0 {
		t.Fatalf("code = %d, stderr = %q", code, stderr.String())
	}
	if stdout.String() != "> hello\necho: hello\n" {
		t.Fatalf("stdout = %q", stdout.String())
	}
	if stderr.String() != "" {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestCLITaskRunUsesOutputLogFallback(t *testing.T) {
	t.Parallel()

	bin := buildTestEcho(t)
	logDir := t.TempDir()
	taskFile := writeCLITaskFile(t, `
provider: testecho
prompt: hello
`)

	var stdout, stderr bytes.Buffer
	code := runWithConfig([]string{"task", "run", "--output-log-dir", logDir, taskFile}, &stdout, &stderr, strings.NewReader(""), runConfig{
		stateDir:    t.TempDir(),
		testEchoBin: bin,
	})
	if code != 0 {
		t.Fatalf("code = %d, stderr = %q", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "output logs in "+logDir+":") ||
		!strings.Contains(stderr.String(), "  stdout: ") || !strings.Contains(stderr.String(), "  stderr: ") {
		t.Fatalf("stderr = %q, want output log paths", stderr.String())
	}
	entries, err := os.ReadDir(logDir)
	if err != nil {
		t.Fatal(err)
	}
	// Raw stdout + raw stderr logs, plus the conservative lifecycle JSONL.
	if len(entries) != 3 {
		t.Fatalf("len(entries) = %d, want 3", len(entries))
	}
}

func TestCLITaskRunPropagatesProviderExit(t *testing.T) {
	mockCodex, cleanup := mockproc.New("codex")
	defer cleanup()
	t.Setenv("A3_CODEX_BIN", mockCodex.Command)

	mockCodex.On(
		mockproc.Args("app-server"),
		mockproc.Flags("--stdio"),
	).Exit(5, "codex failed\n")

	taskFile := writeCLITaskFile(t, `
provider: codex
model: gpt-5.5
sandbox: read-only
prompt: Review this repository.
`)

	var stdout, stderr bytes.Buffer
	code := runWithConfig([]string{"task", "run", taskFile}, &stdout, &stderr, strings.NewReader(""), runConfig{
		stateDir: t.TempDir(),
	})
	if code != 5 {
		t.Fatalf("code = %d, want 5; stderr = %q", code, stderr.String())
	}
	// The compact renderer prints the prompt; the provider's failure output
	// goes to stderr, so stdout holds only the "> prompt" line.
	if stdout.String() != "> Review this repository.\n" {
		t.Fatalf("stdout = %q", stdout.String())
	}
	if !strings.Contains(stderr.String(), "codex failed") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestCLITaskUsageErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "missing subcommand", args: []string{"task"}, want: "task requires subcommand run"},
		{name: "unknown subcommand", args: []string{"task", "show", "task.yaml"}, want: `unknown task command "show"`},
		{name: "missing file", args: []string{"task", "run"}, want: "task run requires exactly one task file"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer
			code := runWithConfig(tt.args, &stdout, &stderr, strings.NewReader(""), runConfig{stateDir: t.TempDir()})
			if code != 2 {
				t.Fatalf("code = %d, want 2", code)
			}
			if !strings.Contains(stderr.String(), tt.want) {
				t.Fatalf("stderr = %q, want %q", stderr.String(), tt.want)
			}
			if stdout.String() != "" {
				t.Fatalf("stdout = %q", stdout.String())
			}
		})
	}
}

func TestCLIConversationsListsState(t *testing.T) {
	t.Parallel()
	bin := buildTestEcho(t)
	cfg := runConfig{stateDir: t.TempDir(), testEchoBin: bin}
	var stdout, stderr bytes.Buffer
	code := runWithConfig([]string{"ask", "--provider", "testecho", "hello"}, &stdout, &stderr, strings.NewReader(""), cfg)
	if code != 0 {
		t.Fatalf("ask code = %d, stderr = %q", code, stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	code = runWithConfig([]string{"conversations"}, &stdout, &stderr, strings.NewReader(""), cfg)
	if code != 0 {
		t.Fatalf("conversations code = %d, stderr = %q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "testecho") || !strings.Contains(stdout.String(), "exited") {
		t.Fatalf("conversations stdout = %q", stdout.String())
	}
}

func TestCLIStopKnownConversation(t *testing.T) {
	t.Parallel()
	bin := buildTestEcho(t)
	stateDir := t.TempDir()
	cfg := runConfig{stateDir: stateDir, testEchoBin: bin}

	eventTap := newCLIConversationEventTap()
	client := a3.New(a3.WithStateDir(stateDir), a3.WithConversationHooks(eventTap.Hooks))
	defer client.Close()
	run, err := client.Start(t.Context(), a3.Request{Provider: a3.TestEcho, CommandPath: bin, ExtraArgs: []string{"hang"}})
	if err != nil {
		t.Fatal(err)
	}
	waitForCLIOutput(t, eventTap.Subscribe(run.ID()), "ready")

	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"stop", run.ID()}, &stdout, &stderr, cfg)
	if code != 0 {
		t.Fatalf("code = %d, stderr = %q", code, stderr.String())
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err := run.Wait(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestCLIFlagParsing(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	code := runWithConfig([]string{"ask", "--provider", "testecho"}, &stdout, &stderr, strings.NewReader(""), runConfig{stateDir: t.TempDir()})
	if code != 2 {
		t.Fatalf("code = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "requires exactly one prompt") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestCLIPromptFileUsageErrors(t *testing.T) {
	t.Parallel()

	promptFile := filepath.Join(t.TempDir(), "prompt.txt")
	if err := os.WriteFile(promptFile, []byte("prompt\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		args []string
		want string
	}{
		{
			name: "ask prompt and prompt file",
			args: []string{"ask", "--provider", "testecho", "--prompt-file", promptFile, "hello"},
			want: "cannot use prompt and --prompt-file together",
		},
		{
			name: "run prompt and prompt file",
			args: []string{"run", "--provider", "codex", "--prompt-file", promptFile, "hello"},
			want: "cannot use prompt and --prompt-file together",
		},
		{
			name: "run prompt file from stdin",
			args: []string{"run", "--provider", "codex", "--prompt-file", "-"},
			want: "run --prompt-file - cannot read the initial prompt from stdin",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer
			code := runWithConfig(tt.args, &stdout, &stderr, strings.NewReader("stdin prompt\n"), runConfig{stateDir: t.TempDir()})
			if code != 2 {
				t.Fatalf("code = %d, want 2; stderr = %q", code, stderr.String())
			}
			if !strings.Contains(stderr.String(), tt.want) {
				t.Fatalf("stderr = %q, want %q", stderr.String(), tt.want)
			}
			if stdout.String() != "" {
				t.Fatalf("stdout = %q", stdout.String())
			}
		})
	}
}

func TestRequestFlagsProviderPrefixedPassthrough(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		args []string
		want a3.Request
	}{
		{
			name: "codex known value",
			args: []string{"--provider", "codex", "--codex-model", "gpt-5.5", "prompt"},
			want: a3.Request{Provider: a3.Codex, Model: "gpt-5.5"},
		},
		{
			name: "codex sandbox",
			args: []string{"--provider", "codex", "--codex-sandbox", "read-only", "prompt"},
			want: a3.Request{Provider: a3.Codex, Sandbox: "read-only"},
		},
		{
			name: "codex equals form",
			args: []string{"--provider", "codex", "--codex-model=gpt-5.5"},
			want: a3.Request{Provider: a3.Codex, Model: "gpt-5.5"},
		},
		{
			name: "codex known value without trailing prompt",
			args: []string{"--provider", "codex", "--codex-model", "gpt-5.5"},
			want: a3.Request{Provider: a3.Codex, Model: "gpt-5.5"},
		},
		{
			name: "claude known value without trailing prompt",
			args: []string{"--provider", "claude", "--claude-model", "sonnet"},
			want: a3.Request{Provider: a3.Claude, Model: "sonnet"},
		},
		{
			name: "claude model",
			args: []string{"--provider", "claude", "--claude-model", "sonnet", "prompt"},
			want: a3.Request{Provider: a3.Claude, Model: "sonnet"},
		},
		{
			name: "opencode unknown value",
			args: []string{"--provider", "opencode", "--opencode-session-mode", "continue", "prompt"},
			want: a3.Request{Provider: a3.Opencode, ExtraArgs: []string{"--session-mode", "continue"}},
		},
		{
			name: "gemini model",
			args: []string{"--provider", "gemini", "--gemini-model", "gemini-2.5-pro", "prompt"},
			want: a3.Request{Provider: a3.Gemini, Model: "gemini-2.5-pro"},
		},
		{
			name: "cursor model",
			args: []string{"--provider", "cursor", "--cursor-model", "gpt-5", "prompt"},
			want: a3.Request{Provider: a3.Cursor, Model: "gpt-5"},
		},
		{
			name: "qwen equals form",
			args: []string{"--provider", "qwen", "--qwen-model=qwen3-coder-plus"},
			want: a3.Request{Provider: a3.Qwen, Model: "qwen3-coder-plus"},
		},
		{
			name: "pi provider and model",
			args: []string{"--provider", "pi", "--pi-provider", "anthropic", "--pi-model", "claude-sonnet-4-5", "prompt"},
			want: a3.Request{Provider: a3.Pi, Model: "claude-sonnet-4-5", ExtraArgs: []string{"--provider", "anthropic"}},
		},
		{
			name: "pi session value without trailing prompt",
			args: []string{"--provider", "pi", "--pi-session", "session-123"},
			want: a3.Request{Provider: a3.Pi, ExtraArgs: []string{"--session", "session-123"}},
		},
		{
			name: "pi system prompt value without trailing prompt",
			args: []string{"--provider", "pi", "--pi-system-prompt", "Be concise."},
			want: a3.Request{Provider: a3.Pi, ExtraArgs: []string{"--system-prompt", "Be concise."}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			req, err := parseRequestForTest(tt.args)
			if err != nil {
				t.Fatal(err)
			}
			if req.Provider != tt.want.Provider || req.Model != tt.want.Model || req.Sandbox != tt.want.Sandbox || !slices.Equal(req.ExtraArgs, tt.want.ExtraArgs) {
				t.Fatalf("request = %#v, want %#v", req, tt.want)
			}
		})
	}
}

func TestRequestFlagsPreserveExplicitA3Flags(t *testing.T) {
	t.Parallel()
	req, err := parseRequestForTest([]string{
		"--provider", "codex",
		"--conversation-refs", "abc",
		"--workdir", "/tmp/work",
		"--output-log-dir", "/tmp/a3-test-logs",
		"--codex-model", "gpt-5.5",
		"prompt",
	})
	if err != nil {
		t.Fatal(err)
	}
	if req.Provider != a3.Codex || req.ConversationRefs != "abc" || req.Workdir != "/tmp/work" || req.OutputLogDir != "/tmp/a3-test-logs" {
		t.Fatalf("request = %#v", req)
	}
	if req.Model != "gpt-5.5" || len(req.ExtraArgs) != 0 {
		t.Fatalf("Model = %q ExtraArgs = %#v", req.Model, req.ExtraArgs)
	}
}

func TestRequestFlagsRejectUnknownCodexAppServerFlag(t *testing.T) {
	t.Parallel()
	_, err := parseRequestForTest([]string{"--provider", "codex", "--codex-fast", "prompt"})
	if err == nil || !strings.Contains(err.Error(), `unsupported Codex app-server option "--codex-fast"`) {
		t.Fatalf("error = %v", err)
	}
}

func TestRequestFlagsEnableDefaultOutputLogs(t *testing.T) {
	t.Parallel()

	req, err := parseRequestForTest([]string{
		"--provider", "testecho",
		"--log-output",
		"prompt",
	})
	if err != nil {
		t.Fatal(err)
	}
	if req.OutputLogDir == "" {
		t.Fatal("OutputLogDir is empty")
	}
	if !strings.HasPrefix(req.OutputLogDir, os.TempDir()) {
		t.Fatalf("OutputLogDir = %q, want under %q", req.OutputLogDir, os.TempDir())
	}
}

func TestRequestFlagsRejectProviderMismatchedNativeFlags(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		args []string
		want string
	}{
		{
			name: "codex flag with claude",
			args: []string{"--provider", "claude", "--codex-sandbox", "read-only"},
			want: "--codex-sandbox requires --provider codex",
		},
		{
			name: "claude flag with codex",
			args: []string{"--provider", "codex", "--claude-fast"},
			want: "--claude-fast requires --provider claude",
		},
		{
			name: "gemini flag with qwen",
			args: []string{"--provider", "qwen", "--gemini-model", "gemini-2.5-pro"},
			want: "--gemini-model requires --provider gemini",
		},
		{
			name: "qwen flag with gemini",
			args: []string{"--provider", "gemini", "--qwen-model", "qwen3-coder-plus"},
			want: "--qwen-model requires --provider qwen",
		},
		{
			name: "pi flag with codex",
			args: []string{"--provider", "codex", "--pi-model", "claude-sonnet-4-5"},
			want: "--pi-model requires --provider pi",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := parseRequestForTest(tt.args)
			if err == nil {
				t.Fatal("err = nil, want mismatch error")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %q, want %q", err, tt.want)
			}
		})
	}
}

func TestRequestFlagsRejectPiTransportNativeFlags(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		args []string
		want string
	}{
		{
			name: "mode",
			args: []string{"--provider", "pi", "--pi-mode", "json", "prompt"},
			want: "--pi-mode is managed by a3 and cannot be set",
		},
		{
			name: "print",
			args: []string{"--provider", "pi", "--pi-print", "prompt"},
			want: "--pi-print is managed by a3 and cannot be set",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := parseRequestForTest(tt.args)
			if err == nil {
				t.Fatal("err = nil, want transport flag error")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %q, want %q", err, tt.want)
			}
		})
	}
}

func TestCLIMismatchedProviderNativeFlagReturnsUsageError(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		args []string
	}{
		{
			name: "ask",
			args: []string{"ask", "--provider", "claude", "--codex-model", "gpt-5.5", "hello"},
		},
		{
			name: "run",
			args: []string{"run", "--provider", "claude", "--codex-model", "gpt-5.5", "hello"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			code := runWithConfig(tt.args, &stdout, &stderr, strings.NewReader(""), runConfig{stateDir: t.TempDir()})
			if code != 2 {
				t.Fatalf("code = %d, want 2", code)
			}
			if !strings.Contains(stderr.String(), "--codex-model requires --provider codex") {
				t.Fatalf("stderr = %q", stderr.String())
			}
			if stdout.String() != "" {
				t.Fatalf("stdout = %q", stdout.String())
			}
		})
	}
}

func TestRunSignalsStopGracefullyThenForcefully(t *testing.T) {
	t.Parallel()

	stopper := &recordingStopper{calls: make(chan bool, 2)}
	waitDone := make(chan struct{})
	sigCh := make(chan os.Signal, 2)
	gracefulStarted := make(chan struct{}, 1)

	done := make(chan struct{})
	go func() {
		defer close(done)
		handleRunSignalChannel(stopper, waitDone, sigCh, func() {
			gracefulStarted <- struct{}{}
		})
	}()

	sigCh <- os.Interrupt
	select {
	case force := <-stopper.calls:
		if force {
			t.Fatal("first interrupt forced stop, want graceful stop")
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for graceful stop")
	}
	select {
	case <-gracefulStarted:
	case <-time.After(time.Second):
		t.Fatal("graceful hook was not called")
	}

	sigCh <- os.Interrupt
	select {
	case force := <-stopper.calls:
		if !force {
			t.Fatal("second interrupt graceful-stopped, want force stop")
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for force stop")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("signal handler did not exit after force stop")
	}
}

func TestRunSignalsExitWhenRunFinishes(t *testing.T) {
	t.Parallel()

	stopper := &recordingStopper{calls: make(chan bool, 1)}
	waitDone := make(chan struct{})
	sigCh := make(chan os.Signal, 1)
	done := make(chan struct{})

	go func() {
		defer close(done)
		handleRunSignalChannel(stopper, waitDone, sigCh, nil)
	}()

	close(waitDone)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("signal handler did not exit after waitDone closed")
	}
	select {
	case force := <-stopper.calls:
		t.Fatalf("unexpected stop call force=%v", force)
	default:
	}
}

func TestRequestFlagsO11yWrap(t *testing.T) {
	t.Parallel()

	off, err := parseRequestForTest([]string{"--provider", "claude"})
	if err != nil {
		t.Fatal(err)
	}
	if off.Instrumenter != nil {
		t.Fatal("Instrumenter is set without --o11y")
	}

	on, err := parseRequestForTest([]string{"--provider", "claude", "--o11y"})
	if err != nil {
		t.Fatal(err)
	}
	if on.Instrumenter == nil {
		t.Fatal("Instrumenter is nil with --o11y")
	}
}

func TestRequestFlagsO11yConfig(t *testing.T) {
	t.Parallel()

	req, err := parseRequestForTest([]string{
		"--provider", "claude",
		"--o11y",
		"--o11y-backend", "grafana_agent",
		"--o11y-tag", "project=hackathon, team=ai",
		"--o11y-tag", "issue=42",
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := req.Instrumenter.Instrument(context.Background(), proc.Command{Path: "claude", Args: []string{"-p", "hello"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"claude", "--tag", "project=hackathon", "--tag", "team=ai", "--tag", "issue=42", "--", "-p", "hello"}
	if got.Path != "agento11y" || !reflect.DeepEqual(got.Args, want) {
		t.Fatalf("instrumented command = %#v, want agento11y %#v", got, want)
	}

	none, err := parseRequestForTest([]string{"--provider", "claude", "--o11y"})
	if err != nil {
		t.Fatal(err)
	}
	got, err = none.Instrumenter.Instrument(context.Background(), proc.Command{Path: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"claude", "--"}; !reflect.DeepEqual(got.Args, want) {
		t.Fatalf("Args = %#v, want %#v", got.Args, want)
	}
}

func TestRequestFlagsRejectUnknownO11yBackend(t *testing.T) {
	t.Parallel()

	_, err := parseRequestForTest([]string{"--provider", "claude", "--o11y", "--o11y-backend", "custom"})
	if err == nil || !strings.Contains(err.Error(), "unknown o11y backend") {
		t.Fatalf("error = %v, want unknown o11y backend", err)
	}
}

func TestLoadTaskFileRequestConfiguresO11yInstrumentation(t *testing.T) {
	t.Parallel()

	path := writeCLITaskFile(t, `
provider: claude
prompt: hello
o11y: true
o11y_backend: grafana_agent
o11y_tags:
  - project=a3
`)
	req, err := loadTaskFileRequest(path, a3.TaskFileDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	if req.Instrumenter == nil {
		t.Fatal("Instrumenter is nil with o11y: true")
	}
	got, err := req.Instrumenter.Instrument(context.Background(), proc.Command{Path: "claude", Args: []string{"-p", "hello"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"claude", "--tag", "project=a3", "--", "-p", "hello"}
	if got.Path != "agento11y" || !reflect.DeepEqual(got.Args, want) {
		t.Fatalf("instrumented command = %#v, want agento11y %#v", got, want)
	}
}

type recordingStopper struct {
	calls chan bool
}

func (s *recordingStopper) Stop(_ context.Context, force bool) error {
	s.calls <- force
	return nil
}

func TestCLIUsageListsSupportedProviders(t *testing.T) {
	t.Parallel()
	var stderr bytes.Buffer

	usage(&stderr)

	for _, want := range []string{
		"claude|codex|gemini|cursor|qwen|opencode|pi|testecho",
		"--cursor-<native-flag>",
		"--gemini-<native-flag>",
		"--qwen-<native-flag>",
		"--pi-<native-flag>",
		"--o11y",
		"a3 providers",
	} {
		if !strings.Contains(stderr.String(), want) {
			t.Fatalf("usage missing %q:\n%s", want, stderr.String())
		}
	}
}

func parseRequestForTest(args []string) (a3.Request, error) {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	flags := requestFlags(fs, runConfig{})
	parseArgs, err := flags.prepareArgs(args)
	if err != nil {
		return a3.Request{}, err
	}
	if err := fs.Parse(parseArgs); err != nil {
		return a3.Request{}, err
	}
	return flags.request()
}

func runCLI(args []string, stdout, stderr *bytes.Buffer, cfg runConfig) int {
	return runWithConfig(args, stdout, stderr, strings.NewReader(""), cfg)
}

func mapLookup(values map[string]string) func(string) (string, bool) {
	return func(key string) (string, bool) {
		value, ok := values[key]
		return value, ok
	}
}

func replaceArg(args []string, old, new string) []string {
	out := make([]string, len(args))
	copy(out, args)
	for i := range out {
		if out[i] == old {
			out[i] = new
		}
	}
	return out
}

func waitForCLIOutput(t *testing.T, events <-chan a3.Event, line string) {
	t.Helper()
	timeout := time.After(time.Second)
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				t.Fatalf("events closed before %q", line)
			}
			if ev.Type == a3.EventStdout && ev.Data == line {
				return
			}
		case <-timeout:
			t.Fatalf("timed out waiting for %q", line)
		}
	}
}

func buildTestEcho(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
	bin := filepath.Join(t.TempDir(), "a3-testecho")
	cmd := exec.Command("go", "build", "-o", bin, "./cmd/a3-testecho")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOFLAGS=-buildvcs=false")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build testecho: %v\n%s", err, out)
	}
	return bin
}

func writeProviderExecutable(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, providerExecutableName(name))
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func providerExecutableName(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

func writeCLITaskFile(t *testing.T, body string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "task.yaml")
	if err := os.WriteFile(path, []byte(strings.TrimPrefix(body, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

type recordingPromptStarter struct {
	mu          sync.Mutex
	outstanding int
	maxSeen     int
}

func (p *recordingPromptStarter) StartPrompt(_ context.Context, _ a3.Request, prompt string) (cliStartedConversation, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.outstanding++
	if p.outstanding > p.maxSeen {
		p.maxSeen = p.outstanding
	}
	return &recordingPromptProcess{starter: p, prompt: prompt}, nil
}

type recordingPromptProcess struct {
	starter *recordingPromptStarter
	prompt  string
}

func (c *recordingPromptProcess) Wait(context.Context) (a3.Result, error) {
	c.starter.mu.Lock()
	c.starter.outstanding--
	c.starter.mu.Unlock()
	return a3.Result{Output: "out " + c.prompt + "\n"}, nil
}

type manualPromptStarter struct {
	processes chan *manualPromptProcess
}

func newManualPromptStarter() *manualPromptStarter {
	return &manualPromptStarter{processes: make(chan *manualPromptProcess, 16)}
}

func (p *manualPromptStarter) StartPrompt(_ context.Context, _ a3.Request, prompt string) (cliStartedConversation, error) {
	process := &manualPromptProcess{
		prompt: prompt,
		done:   make(chan struct{}),
	}
	p.processes <- process
	return process, nil
}

func (p *manualPromptStarter) nextProcess(t *testing.T) *manualPromptProcess {
	t.Helper()
	select {
	case process := <-p.processes:
		return process
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for prompt process")
		return nil
	}
}

type manualPromptProcess struct {
	prompt string
	done   chan struct{}
	result a3.Result
	err    error
}

func (c *manualPromptProcess) Wait(ctx context.Context) (a3.Result, error) {
	select {
	case <-c.done:
		return c.result, c.err
	case <-ctx.Done():
		return a3.Result{}, ctx.Err()
	}
}

func (c *manualPromptProcess) finish(result a3.Result, err error) {
	c.result = result
	c.err = err
	close(c.done)
}

type streamCapture struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	lines chan string
}

func newStreamCapture() *streamCapture {
	return &streamCapture{lines: make(chan string, 16)}
}

func (w *streamCapture) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf.Write(p)
	for _, line := range strings.Split(string(p), "\n") {
		if line == "" {
			continue
		}
		select {
		case w.lines <- line:
		default:
		}
	}
	return len(p), nil
}

func (w *streamCapture) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

func (w *streamCapture) nextLine(t *testing.T) string {
	t.Helper()
	select {
	case line := <-w.lines:
		return line
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for output line")
		return ""
	}
}
