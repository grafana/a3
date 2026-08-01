// Package mockproc creates temporary subprocess test doubles.
package mockproc

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// Mock is a fake command process with configurable responses.
type Mock struct {
	// Command is the absolute path to the generated executable.
	Command string

	// Dir is the temporary directory containing Command and its state files.
	Dir string

	configPath string
	callsPath  string

	mu    sync.Mutex
	rules []ruleConfig
}

// Call records one invocation of the generated command.
type Call struct {
	// Args are the command arguments recorded for the invocation.
	Args []string `json:"args"`
}

// Matcher describes part of a command invocation that a stub should match.
type Matcher struct {
	typ    string
	values []string
}

// Stub configures the response for one matched command invocation.
type Stub struct {
	mock  *Mock
	index int
}

type envSetter interface {
	Helper()
	Setenv(string, string)
}

type configFile struct {
	Rules []ruleConfig `json:"rules"`
}

type ruleConfig struct {
	Matchers []matcherConfig `json:"matchers"`
	Stdout   string          `json:"stdout"`
	Stderr   string          `json:"stderr"`
	ExitCode int             `json:"exit_code"`
	Ready    bool            `json:"ready"`
}

type matcherConfig struct {
	Type   string   `json:"type"`
	Values []string `json:"values"`
}

// New creates a mock command and panics if setup fails.
//
// The optional name sets the executable's basename, for example New("gh").
func New(names ...string) (*Mock, func()) {
	mock, cleanup, err := NewErr(names...)
	if err != nil {
		panic(err)
	}
	return mock, cleanup
}

// NewErr creates a mock command and returns setup errors to the caller.
//
// The returned cleanup function removes the mock command and its state files.
func NewErr(names ...string) (*Mock, func(), error) {
	dir, err := os.MkdirTemp("", "mockproc-*")
	if err != nil {
		return nil, nil, fmt.Errorf("create mockproc temp dir: %w", err)
	}

	cleanup := func() {
		if err := os.RemoveAll(dir); err != nil {
			panic(fmt.Errorf("remove mockproc temp dir: %w", err))
		}
	}

	command := filepath.Join(dir, commandName(names...))
	mock := &Mock{
		Command:    command,
		Dir:        dir,
		configPath: filepath.Join(dir, "rules.json"),
		callsPath:  filepath.Join(dir, "calls.jsonl"),
	}

	if err := buildHelperCommand(command); err != nil {
		if removeErr := os.RemoveAll(dir); removeErr != nil {
			return nil, nil, errors.Join(err, removeErr)
		}
		return nil, nil, err
	}
	if err := mock.saveLocked(); err != nil {
		if removeErr := os.RemoveAll(dir); removeErr != nil {
			return nil, nil, errors.Join(err, removeErr)
		}
		return nil, nil, err
	}

	return mock, cleanup, nil
}

// Args matches the non-flag positional arguments exactly.
func Args(values ...string) Matcher {
	return Matcher{typ: "args", values: append([]string(nil), values...)}
}

// Flags matches a contiguous flag sequence, including --flag=value for pairs.
func Flags(values ...string) Matcher {
	return Matcher{typ: "flags", values: append([]string(nil), values...)}
}

// On creates a stub for command invocations that satisfy all matchers.
func (m *Mock) On(matchers ...Matcher) *Stub {
	m.mu.Lock()
	defer m.mu.Unlock()

	rule := ruleConfig{}
	for _, matcher := range matchers {
		rule.Matchers = append(rule.Matchers, matcher.config())
	}
	m.rules = append(m.rules, rule)

	return &Stub{mock: m, index: len(m.rules) - 1}
}

// Calls returns every invocation recorded by the mock command.
func (m *Mock) Calls() ([]Call, error) {
	file, err := os.Open(m.callsPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open mockproc calls: %w", err)
	}
	closeFile := func(existing error) error {
		closeErr := file.Close()
		if existing != nil {
			return errors.Join(existing, closeErr)
		}
		if closeErr != nil {
			return fmt.Errorf("close mockproc calls: %w", closeErr)
		}
		return nil
	}

	var calls []Call
	sc := bufio.NewScanner(file)
	for sc.Scan() {
		var call Call
		if err := json.Unmarshal(sc.Bytes(), &call); err != nil {
			return nil, closeFile(fmt.Errorf("decode mockproc call: %w", err))
		}
		calls = append(calls, call)
	}
	if err := sc.Err(); err != nil {
		return nil, closeFile(fmt.Errorf("scan mockproc calls: %w", err))
	}
	return calls, closeFile(nil)
}

// PrependPath puts the mock command directory first on PATH for a test.
func (m *Mock) PrependPath(t envSetter) {
	t.Helper()

	path := m.Dir
	if old := os.Getenv("PATH"); old != "" {
		path += string(os.PathListSeparator) + old
	}
	t.Setenv("PATH", path)
}

// Reply writes stdout and exits successfully for this stub.
func (s *Stub) Reply(stdout string) *Stub {
	s.update(func(rule *ruleConfig) {
		rule.Stdout = stdout
		rule.Stderr = ""
		rule.ExitCode = 0
		rule.Ready = true
	})
	return s
}

// Exit writes stderr and exits with code for this stub.
func (s *Stub) Exit(code int, stderr string) *Stub {
	s.update(func(rule *ruleConfig) {
		rule.Stdout = ""
		rule.Stderr = stderr
		rule.ExitCode = code
		rule.Ready = true
	})
	return s
}

func (s *Stub) update(fn func(*ruleConfig)) {
	s.mock.mu.Lock()
	defer s.mock.mu.Unlock()

	fn(&s.mock.rules[s.index])
	if err := s.mock.saveLocked(); err != nil {
		panic(err)
	}
}

func (m *Mock) saveLocked() error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	if err := enc.Encode(configFile{Rules: m.rules}); err != nil {
		return fmt.Errorf("encode mockproc rules: %w", err)
	}
	if err := os.WriteFile(m.configPath, buf.Bytes(), 0o600); err != nil {
		return fmt.Errorf("write mockproc rules: %w", err)
	}
	return nil
}

func (m Matcher) config() matcherConfig {
	return matcherConfig{
		Type:   m.typ,
		Values: append([]string(nil), m.values...),
	}
}

func commandName(names ...string) string {
	name := "mockproc"
	if len(names) > 0 && strings.TrimSpace(names[0]) != "" {
		name = filepath.Base(names[0])
	}
	if runtime.GOOS == "windows" && filepath.Ext(name) == "" {
		name += ".exe"
	}
	return name
}

func buildHelperCommand(command string) (err error) {
	srcDir, err := os.MkdirTemp("", "mockproc-helper-*")
	if err != nil {
		return fmt.Errorf("create mockproc helper source dir: %w", err)
	}
	defer func() {
		if removeErr := os.RemoveAll(srcDir); removeErr != nil {
			err = errors.Join(err, fmt.Errorf("remove mockproc helper source dir: %w", removeErr))
		}
	}()

	if err := os.WriteFile(filepath.Join(srcDir, "go.mod"), []byte("module mockproc-helper\n\ngo 1.24\n"), 0o600); err != nil {
		return fmt.Errorf("write mockproc helper go.mod: %w", err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "main.go"), []byte(helperSource), 0o600); err != nil {
		return fmt.Errorf("write mockproc helper source: %w", err)
	}

	cmd := exec.Command("go", "build", "-o", command, ".")
	cmd.Dir = srcDir
	cmd.Env = append(os.Environ(), "GOFLAGS=-buildvcs=false")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("build mockproc helper: %w\n%s", err, out)
	}
	return nil
}

const helperSource = `package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type configFile struct {
	Rules []ruleConfig ` + "`json:\"rules\"`" + `
}

type ruleConfig struct {
	Matchers []matcherConfig ` + "`json:\"matchers\"`" + `
	Stdout   string          ` + "`json:\"stdout\"`" + `
	Stderr   string          ` + "`json:\"stderr\"`" + `
	ExitCode int             ` + "`json:\"exit_code\"`" + `
	Ready    bool            ` + "`json:\"ready\"`" + `
}

type matcherConfig struct {
	Type   string   ` + "`json:\"type\"`" + `
	Values []string ` + "`json:\"values\"`" + `
}

type call struct {
	Args []string ` + "`json:\"args\"`" + `
}

func main() {
	dir, err := executableDir()
	if err != nil {
		fail(err)
	}

	args := os.Args[1:]
	if err := recordCall(filepath.Join(dir, "calls.jsonl"), args); err != nil {
		fail(err)
	}

	config, err := readConfig(filepath.Join(dir, "rules.json"))
	if err != nil {
		fail(err)
	}

	for _, rule := range config.Rules {
		if !rule.matches(args) {
			continue
		}
		if _, err := fmt.Fprint(os.Stdout, rule.Stdout); err != nil {
			fail(err)
		}
		if _, err := fmt.Fprint(os.Stderr, rule.Stderr); err != nil {
			fail(err)
		}
		os.Exit(rule.ExitCode)
	}

	fmt.Fprintf(os.Stderr, "mockproc: unexpected args: %s\n", strings.Join(args, " "))
	os.Exit(1)
}

func executableDir() (string, error) {
	path, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("get mockproc executable path: %w", err)
	}
	return filepath.Dir(path), nil
}

func recordCall(path string, args []string) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open mockproc call log: %w", err)
	}

	encodeErr := json.NewEncoder(file).Encode(call{Args: args})
	closeErr := file.Close()
	if encodeErr != nil {
		return errors.Join(fmt.Errorf("encode mockproc call: %w", encodeErr), closeErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close mockproc call log: %w", closeErr)
	}
	return nil
}

func readConfig(path string) (configFile, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return configFile{}, nil
	}
	if err != nil {
		return configFile{}, fmt.Errorf("read mockproc rules: %w", err)
	}

	var config configFile
	if err := json.Unmarshal(data, &config); err != nil {
		return configFile{}, fmt.Errorf("decode mockproc rules: %w", err)
	}
	return config, nil
}

func (r ruleConfig) matches(args []string) bool {
	if !r.Ready {
		return false
	}
	for _, matcher := range r.Matchers {
		switch matcher.Type {
		case "args":
			if !equalStrings(positionalArgs(args), matcher.Values) {
				return false
			}
		case "flags":
			if !matchFlags(args, matcher.Values) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func positionalArgs(args []string) []string {
	var positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if strings.HasPrefix(arg, "--") {
			if strings.Contains(arg, "=") {
				continue
			}
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
			}
			continue
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
			}
			continue
		}
		positional = append(positional, arg)
	}
	return positional
}

func matchFlags(args, want []string) bool {
	if len(want) == 0 {
		return true
	}
	if containsSequence(args, want) {
		return true
	}
	if len(want) == 2 && strings.HasPrefix(want[0], "--") {
		equalsForm := want[0] + "=" + want[1]
		for _, arg := range args {
			if arg == equalsForm {
				return true
			}
		}
	}
	return false
}

func containsSequence(args, want []string) bool {
	if len(want) > len(args) {
		return false
	}
	for i := 0; i <= len(args)-len(want); i++ {
		if equalStrings(args[i:i+len(want)], want) {
			return true
		}
	}
	return false
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func fail(err error) {
	fmt.Fprintf(os.Stderr, "mockproc: %v\n", err)
	os.Exit(125)
}
`
