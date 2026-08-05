// Test overview:
//
// System under test: Codex provider command builder.
// These tests exercise app-server transport selection and native extra arguments.
// The suite protects provider-specific CLI arguments from regressions.

package codex

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/grafana/a3/internal/providers"
	appserver "github.com/grafana/a3/internal/providers/codex/internal/appserver"
	"github.com/grafana/a3/pkg/proc"
)

func TestBuildAddsAppServerAndNativeArgs(t *testing.T) {
	t.Parallel()

	req := providers.Request{
		CommandPath:  "codex",
		Prompt:       "hello",
		Continuation: "def",
		ExtraArgs:    []string{"-c", `model="gpt-5.5"`, "--enable", "feature"},
	}
	spec, err := Build(req)
	if err != nil {
		t.Fatal(err)
	}

	wantArgs := []string{"app-server", "--stdio", "-c", `model="gpt-5.5"`, "--enable", "feature"}
	if spec.Path != "codex" || !reflect.DeepEqual(spec.Args, wantArgs) {
		t.Fatalf("got %q %#v, want codex %#v", spec.Path, spec.Args, wantArgs)
	}
}

func TestBuildPreservesArgumentsForProcessLocalExtraRoots(t *testing.T) {
	t.Parallel()

	spec, err := Build(providers.Request{
		CommandPath: "codex",
		Skills: providers.SkillPolicy{
			ExtraRoots: []string{"/skills/extra"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(spec.Args, []string{"app-server", "--stdio"}) {
		t.Fatalf("args = %#v, want unchanged app-server transport", spec.Args)
	}
}

func TestBuildRejectsUnsupportedAndConflictingSkillPolicies(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		req    providers.Request
		reason string
	}{
		{
			name: "named selection is unsupported",
			req: providers.Request{Skills: providers.SkillPolicy{
				Mode: "only", Skills: []providers.SkillRef{{Name: "review"}},
			}},
			reason: "only",
		},
		{
			name: "config flag conflicts",
			req: providers.Request{
				Skills:    providers.SkillPolicy{ExtraRoots: []string{"/skills/extra"}},
				ExtraArgs: []string{"-c", `skills.config=[]`},
			},
			reason: "conflicts",
		},
		{
			name: "top-level config conflicts",
			req: providers.Request{
				Skills:    providers.SkillPolicy{ExtraRoots: []string{"/skills/extra"}},
				ExtraArgs: []string{"-c", ` skills = { config = [] }`},
			},
			reason: "conflicts",
		},
		{
			name: "top-level equals config conflicts",
			req: providers.Request{
				Skills:    providers.SkillPolicy{ExtraRoots: []string{"/skills/extra"}},
				ExtraArgs: []string{`--config=skills={ config = [] }`},
			},
			reason: "conflicts",
		},
		{
			name: "skill feature toggle conflicts",
			req: providers.Request{
				Skills:    providers.SkillPolicy{ExtraRoots: []string{"/skills/extra"}},
				ExtraArgs: []string{"--disable", "skills"},
			},
			reason: "conflicts",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Build(tt.req)
			if !errors.Is(err, providers.ErrSkillPolicyUnsupported) {
				t.Fatalf("error = %v, want ErrSkillPolicyUnsupported", err)
			}
			if !strings.Contains(err.Error(), tt.reason) {
				t.Fatalf("error = %v, want reason %q", err, tt.reason)
			}
		})
	}
}

func TestRuntimeReportsNativeThreadID(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	var got string
	runtime := NewRuntime(&stdin, RuntimeConfig{Prompt: "hello"}, RuntimeCallbacks{
		Continuation: func(id string) error {
			got = id
			return nil
		},
	})
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	runtime.HandleLine(`{"id":1,"result":{}}`)
	runtime.HandleLine(`{"id":2,"result":{"thread":{"id":"thread-1"}}}`)
	if got != "thread-1" {
		t.Fatalf("continuation = %q, want thread-1", got)
	}
}

func TestRuntimePassesExtraRootsToAppServer(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	runtime := NewRuntime(&stdin, RuntimeConfig{ExtraRoots: []string{"/skills/extra"}}, RuntimeCallbacks{})
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	runtime.HandleLine(`{"id":1,"result":{}}`)
	if !strings.Contains(stdin.String(), `"method":"skills/extraRoots/set"`) ||
		!strings.Contains(stdin.String(), `"extraRoots":["/skills/extra"]`) {
		t.Fatalf("stdin = %q, want process-local extra roots request", stdin.String())
	}
}

func TestParseOwnsCodexAppServerEvents(t *testing.T) {
	t.Parallel()

	event := Parse(`{"method":"thread/started","params":{"thread":{"id":"thread-1"}}}`)
	if !event.Recognized || event.Continuation != "thread-1" {
		t.Fatalf("thread event = %#v", event)
	}
	event = Parse(`{"method":"item/agentMessage/delta","params":{"itemId":"message-1","delta":"hello"}}`)
	wantText := []providers.TextFragment{{ID: "message-1", Delta: "hello"}}
	if !reflect.DeepEqual(event.Text, wantText) {
		t.Fatalf("text = %#v, want %#v", event.Text, wantText)
	}
}

func TestInspectSkillsMapsStructuredAppServerCatalog(t *testing.T) {
	t.Parallel()

	req := providers.SkillInspectionRequest{
		CommandPath: "custom-codex",
		Workdir:     "/workspace",
		Env:         []string{"CODEX_HOME=/tmp/codex-home"},
	}
	deps := skillInspectionDependencies{
		resolve: func(command, workdir string) (string, error) {
			if command != "custom-codex" || workdir != "/workspace" {
				t.Fatalf("resolve(%q, %q)", command, workdir)
			}
			return "/resolved/custom-codex", nil
		},
		inspect: func(_ context.Context, spec providers.CommandSpec) (appserver.SkillInspection, error) {
			want := providers.CommandSpec{
				Path:    "/resolved/custom-codex",
				Args:    []string{"app-server", "--stdio"},
				Env:     []string{"CODEX_HOME=/tmp/codex-home"},
				Workdir: "/workspace",
			}
			if !reflect.DeepEqual(spec, want) {
				t.Fatalf("app-server spec = %#v, want %#v", spec, want)
			}
			return appserver.SkillInspection{
				Supported:  true,
				Partial:    true,
				ExtraRoots: true,
				Skills: []appserver.InspectedSkill{
					{Name: "review", Description: "Review code", Location: "/skills/review/SKILL.md", Origin: "project", Enabled: "enabled"},
				},
				Diagnostics: []appserver.SkillDiagnostic{{Location: "/skills/broken/SKILL.md", Message: "invalid frontmatter"}},
			}, nil
		},
		version: func(_ context.Context, path string, spec providers.CommandSpec) (string, error) {
			if path != "/resolved/custom-codex" || spec.Workdir != "/workspace" {
				t.Fatalf("version path/spec = %q %#v", path, spec)
			}
			return "codex-cli 1.2.3\n", nil
		},
	}

	got, err := inspectSkills(context.Background(), req, deps)
	if err != nil {
		t.Fatal(err)
	}
	want := providers.SkillInspection{
		Command: "custom-codex",
		Path:    "/resolved/custom-codex",
		Version: "1.2.3",
		Support: providers.SkillSupport{
			Catalog:     providers.SkillCatalogPartial,
			DisableAll:  providers.SkillEnforcementUnsupported,
			SelectOnly:  providers.SkillEnforcementUnsupported,
			DisableSome: providers.SkillEnforcementUnsupported,
			ExtraRoots:  true,
			Activity:    providers.SkillActivityNative,
		},
		Skills: []providers.Skill{{
			Name: "review", Description: "Review code", Location: "/skills/review/SKILL.md",
			Origin: "project", Enabled: "enabled",
		}},
		Diagnostics: []providers.SkillDiagnostic{{Location: "/skills/broken/SKILL.md", Message: "invalid frontmatter"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("inspection = %#v, want %#v", got, want)
	}
}

func TestInspectSkillsReturnsUnsupportedForOldAppServerAndVersionDiagnostic(t *testing.T) {
	t.Parallel()

	deps := skillInspectionDependencies{
		resolve: func(command, _ string) (string, error) { return "/resolved/" + command, nil },
		inspect: func(context.Context, providers.CommandSpec) (appserver.SkillInspection, error) {
			return appserver.SkillInspection{}, nil
		},
		version: func(context.Context, string, providers.CommandSpec) (string, error) {
			return "development build", nil
		},
	}
	got, err := inspectSkills(context.Background(), providers.SkillInspectionRequest{CommandPath: "codex-old"}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if got.Support.Catalog != providers.SkillCatalogUnsupported || got.Version != "" {
		t.Fatalf("inspection = %#v", got)
	}
	if len(got.Diagnostics) != 1 || !strings.Contains(got.Diagnostics[0].Message, "version") {
		t.Fatalf("diagnostics = %#v, want version warning", got.Diagnostics)
	}
}

func TestInspectSkillsReturnsResolutionAndTransportFailures(t *testing.T) {
	t.Parallel()

	missing := errors.New("not found")
	_, err := inspectSkills(context.Background(), providers.SkillInspectionRequest{CommandPath: "missing-codex"}, skillInspectionDependencies{
		resolve: func(string, string) (string, error) { return "", missing },
	})
	if !errors.Is(err, missing) || !strings.Contains(err.Error(), "missing-codex") {
		t.Fatalf("missing executable error = %v", err)
	}

	transport := errors.New("unexpected EOF")
	_, err = inspectSkills(context.Background(), providers.SkillInspectionRequest{CommandPath: "codex"}, skillInspectionDependencies{
		resolve: func(string, string) (string, error) { return "/resolved/codex", nil },
		inspect: func(context.Context, providers.CommandSpec) (appserver.SkillInspection, error) {
			return appserver.SkillInspection{}, transport
		},
	})
	if !errors.Is(err, transport) {
		t.Fatalf("transport error = %v", err)
	}
}

func TestInspectStartedAppServerPrefersCanceledContextOverClosedStdout(t *testing.T) {
	for range 100 {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := inspectStartedAppServer(ctx, &closedInspectionProcess{
			stdin: &inspectionWriteCloser{},
		}, "/workspace")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}
	}
}

func TestInspectStartedAppServerReturnsCancellationAndCleansUpAfterInitialWriteFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	process := &closedInspectionProcess{}
	process.stdin = &cancelingInspectionWriter{cancel: cancel}

	_, err := inspectStartedAppServer(ctx, process, "/workspace")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	writer := process.stdin.(*cancelingInspectionWriter)
	if !writer.closed || !process.killed || !process.waited {
		t.Fatalf("cleanup = close:%t kill:%t wait:%t, want all true", writer.closed, process.killed, process.waited)
	}
}

type closedInspectionProcess struct {
	stdin  io.WriteCloser
	killed bool
	waited bool
}

func (p *closedInspectionProcess) PID() int               { return 1 }
func (p *closedInspectionProcess) PGID() int              { return 1 }
func (p *closedInspectionProcess) Stdin() io.WriteCloser  { return p.stdin }
func (p *closedInspectionProcess) Stdout() io.Reader      { return strings.NewReader("") }
func (p *closedInspectionProcess) Stderr() io.Reader      { return strings.NewReader("") }
func (p *closedInspectionProcess) Wait() error            { p.waited = true; return nil }
func (p *closedInspectionProcess) Signal(os.Signal) error { return nil }
func (p *closedInspectionProcess) Kill() error            { p.killed = true; return nil }

type inspectionWriteCloser struct {
	bytes.Buffer
}

func (w *inspectionWriteCloser) Close() error { return nil }

type cancelingInspectionWriter struct {
	cancel context.CancelFunc
	closed bool
}

func (w *cancelingInspectionWriter) Write([]byte) (int, error) {
	w.cancel()
	return 0, io.ErrClosedPipe
}

func (w *cancelingInspectionWriter) Close() error {
	w.closed = true
	return nil
}

var _ proc.Process = (*closedInspectionProcess)(nil)
