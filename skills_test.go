package a3

import (
	"context"
	"errors"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	providerinternal "github.com/grafana/a3/internal/providers"
	"github.com/grafana/a3/pkg/proc"
)

func TestInspectSkillsDispatchesProvidersWithUnsupportedCatalogs(t *testing.T) {
	t.Parallel()

	path := t.TempDir() + "/agent"
	if err := os.WriteFile(path, []byte("#!/bin/sh\nprintf 'agent 1.2.3\\n'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		provider Provider
		activity SkillActivitySupport
	}{
		{provider: Claude, activity: SkillActivityNative},
		{provider: Gemini, activity: SkillActivityNative},
		{provider: Cursor, activity: SkillActivityUnsupported},
	}
	for _, tt := range tests {
		t.Run(string(tt.provider), func(t *testing.T) {
			got, err := InspectSkills(context.Background(), SkillInspectionRequest{
				Provider: tt.provider, CommandPath: path,
			})
			if err != nil {
				t.Fatal(err)
			}
			if got.Provider != tt.provider || got.Support.Catalog != SkillCatalogUnsupported || got.Support.Activity != tt.activity {
				t.Fatalf("inspection = %#v", got)
			}
		})
	}
}

func TestStartAppliesOpenCodeModelOnlyPolicyToProcessEnvironment(t *testing.T) {
	t.Parallel()

	runner := newFakeRunner()
	client := New(
		withProcessRunner(runner),
		withSkillInspector(func(context.Context, SkillInspectionRequest) (SkillInspection, error) {
			return SkillInspection{
				Provider: Opencode,
				Support: SkillSupport{
					Catalog: SkillCatalogComplete, SelectOnly: SkillEnforcementModelOnly,
				},
				Skills: []Skill{{Name: "review", Location: "/skills/review/SKILL.md"}},
			}, nil
		}),
	)
	defer client.Close()
	conversation, err := client.Start(context.Background(), Request{
		Provider: Opencode,
		Prompt:   "review",
		Skills: SkillPolicy{
			Mode: SkillModeOnly, Skills: []SkillRef{{Location: "/skills/review/SKILL.md"}}, AllowModelOnly: true,
		},
		Env: []string{`OPENCODE_CONFIG_CONTENT={"theme":"dark"}`},
	})
	if err != nil {
		t.Fatal(err)
	}
	process := runner.waitForProcess(t)
	joined := strings.Join(process.spec.Env, "\n")
	if !strings.Contains(joined, `"skill":{"*":"deny","review":"allow"}`) || !strings.Contains(joined, `"theme":"dark"`) {
		t.Fatalf("process env = %q, want merged model-only skill policy", joined)
	}
	process.finish(nil)
	_, _ = conversation.Wait(context.Background())
}

func TestStartVerifiesExactPiRegistryBeforeInitialPrompt(t *testing.T) {
	t.Parallel()

	runner := newFakeRunner()
	client := New(
		withProcessRunner(runner),
		withSkillInspector(func(context.Context, SkillInspectionRequest) (SkillInspection, error) {
			return SkillInspection{
				Provider: Pi,
				Support: SkillSupport{
					Catalog: SkillCatalogComplete, SelectOnly: SkillEnforcementExact,
				},
				Skills: []Skill{{Name: "review", Location: "/skills/review/SKILL.md"}},
			}, nil
		}),
	)
	defer client.Close()
	started := make(chan *Conversation, 1)
	startErr := make(chan error, 1)
	go func() {
		conversation, err := client.Start(context.Background(), Request{
			Provider: Pi, Prompt: "review this",
			Skills: SkillPolicy{Mode: SkillModeOnly, Skills: []SkillRef{{Name: "review"}}},
		})
		started <- conversation
		startErr <- err
	}()
	process := runner.waitForProcess(t)
	commands := waitForRPCCommands(t, process.stdin, 1)
	if commands[0]["type"] != "get_commands" || strings.Contains(process.stdin.String(), `"type":"prompt"`) {
		t.Fatalf("pre-prompt input = %q, want only get_commands", process.stdin.String())
	}
	id, _ := commands[0]["id"].(string)
	process.stdout.WriteString(`{"id":"` + id + `","type":"response","command":"get_commands","success":true,"data":{"commands":[{"name":"skill:review","description":"Review","source":"skill","location":"path","path":"/skills/review/SKILL.md"}]}}` + "\n")
	conversation := <-started
	if err := <-startErr; err != nil {
		t.Fatal(err)
	}
	waitForRecordedInput(t, process.stdin, `"type":"prompt"`)
	if !reflect.DeepEqual(process.spec.Args, []string{"--mode", "rpc", "--no-skills", "--skill", "/skills/review/SKILL.md"}) {
		t.Fatalf("Pi args = %#v", process.spec.Args)
	}

	commands = waitForRPCCommands(t, process.stdin, 2)
	promptID, _ := commands[1]["id"].(string)
	process.stdout.WriteString(`{"id":"` + promptID + `","type":"response","command":"prompt","success":true}` + "\n")
	if err := conversation.Input().Close(); err != nil {
		t.Fatal(err)
	}
	process.stdout.WriteString(`{"type":"agent_settled"}` + "\n")
	commands = waitForRPCCommands(t, process.stdin, 3)
	stateID, _ := commands[2]["id"].(string)
	process.stdout.WriteString(`{"id":"` + stateID + `","type":"response","command":"get_state","success":true,"data":{}}` + "\n")
	waitForClosedStdin(t, process.stdin)
	process.finish(nil)
	if _, err := conversation.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestStartRejectsInjectedPiSkillBeforeInitialPrompt(t *testing.T) {
	t.Parallel()

	runner := newFakeRunner()
	client := New(
		withProcessRunner(runner),
		withSkillInspector(func(context.Context, SkillInspectionRequest) (SkillInspection, error) {
			return SkillInspection{
				Provider: Pi,
				Support:  SkillSupport{Catalog: SkillCatalogComplete, DisableAll: SkillEnforcementExact},
			}, nil
		}),
	)
	defer client.Close()
	startErr := make(chan error, 1)
	go func() {
		_, err := client.Start(context.Background(), Request{
			Provider: Pi, Prompt: "must not be sent", Skills: SkillPolicy{Mode: SkillModeNone},
		})
		startErr <- err
	}()
	process := runner.waitForProcess(t)
	commands := waitForRPCCommands(t, process.stdin, 1)
	id, _ := commands[0]["id"].(string)
	process.stdout.WriteString(`{"id":"` + id + `","type":"response","command":"get_commands","success":true,"data":{"commands":[{"name":"skill:injected","source":"skill","location":"path","path":"/extension/injected/SKILL.md"}]}}` + "\n")
	select {
	case <-process.killCh:
		process.finish(errors.New("killed"))
	case <-time.After(time.Second):
		t.Fatal("Pi process was not killed after registry mismatch")
	}
	err := <-startErr
	if !errors.Is(err, ErrSkillPolicyUnsupported) || !strings.Contains(err.Error(), "unexpected") {
		t.Fatalf("Start error = %v, want unexpected skill policy error", err)
	}
	if strings.Contains(process.stdin.String(), `"type":"prompt"`) {
		t.Fatalf("initial prompt was sent: %s", process.stdin.String())
	}
}

func TestStartReturnsWhenPiExitsDuringRegistryVerification(t *testing.T) {
	t.Parallel()

	runner := newFakeRunner()
	client := New(
		withProcessRunner(runner),
		withSkillInspector(func(context.Context, SkillInspectionRequest) (SkillInspection, error) {
			return SkillInspection{
				Provider: Pi,
				Support:  SkillSupport{Catalog: SkillCatalogComplete, DisableAll: SkillEnforcementExact},
			}, nil
		}),
	)
	defer client.Close()
	startErr := make(chan error, 1)
	go func() {
		_, err := client.Start(context.Background(), Request{
			Provider: Pi, Prompt: "must not be sent", Skills: SkillPolicy{Mode: SkillModeNone},
		})
		startErr <- err
	}()
	process := runner.waitForProcess(t)
	waitForRPCCommands(t, process.stdin, 1)
	process.finish(errors.New("pi exited"))

	select {
	case err := <-startErr:
		if !errors.Is(err, io.EOF) || errors.Is(err, ErrSkillPolicyUnsupported) {
			t.Fatalf("Start error = %v, want preserved EOF transport error", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Start remained blocked after Pi exited")
	}
	if strings.Contains(process.stdin.String(), `"type":"prompt"`) {
		t.Fatalf("initial prompt was sent: %s", process.stdin.String())
	}
}

func TestStartPreservesCancellationDuringPiRegistryVerification(t *testing.T) {
	t.Parallel()

	runner := newFakeRunner()
	client := New(
		withProcessRunner(runner),
		withSkillInspector(func(context.Context, SkillInspectionRequest) (SkillInspection, error) {
			return SkillInspection{
				Provider: Pi,
				Support:  SkillSupport{Catalog: SkillCatalogComplete, DisableAll: SkillEnforcementExact},
			}, nil
		}),
	)
	defer client.Close()
	ctx, cancel := context.WithCancel(context.Background())
	startErr := make(chan error, 1)
	go func() {
		_, err := client.Start(ctx, Request{
			Provider: Pi,
			Prompt:   "must not be sent",
			Skills:   SkillPolicy{Mode: SkillModeNone},
		})
		startErr <- err
	}()
	process := runner.waitForProcess(t)
	waitForRPCCommands(t, process.stdin, 1)

	cancel()
	select {
	case <-process.killCh:
		process.finish(errors.New("killed"))
	case <-time.After(time.Second):
		t.Fatal("Pi process was not killed after registry verification cancellation")
	}
	err := <-startErr
	if !errors.Is(err, ErrStopped) || !errors.Is(err, context.Canceled) {
		t.Fatalf("Start error = %v, want ErrStopped and context.Canceled", err)
	}
	if errors.Is(err, ErrSkillPolicyUnsupported) {
		t.Fatalf("Start cancellation was reported as unsupported policy: %v", err)
	}
	if strings.Contains(process.stdin.String(), `"type":"prompt"`) {
		t.Fatalf("initial prompt was sent: %s", process.stdin.String())
	}
}

func TestGeminiTemporaryPolicyCleanupLifecycle(t *testing.T) {
	t.Parallel()

	inspector := func(context.Context, SkillInspectionRequest) (SkillInspection, error) {
		return SkillInspection{
			Provider: Gemini,
			Support:  SkillSupport{Catalog: SkillCatalogUnsupported, DisableAll: SkillEnforcementModelOnly},
		}, nil
	}
	request := Request{
		Provider: Gemini, Prompt: "hello",
		Skills: SkillPolicy{Mode: SkillModeNone, AllowModelOnly: true},
	}

	t.Run("startup failure", func(t *testing.T) {
		runner := &capturingFailureRunner{}
		client := New(withProcessRunner(runner), withSkillInspector(inspector))
		defer client.Close()
		_, err := client.Start(context.Background(), request)
		if err == nil {
			t.Fatal("Start succeeded, want startup failure")
		}
		assertRemovedPolicyPath(t, geminiPolicyPath(t, runner.spec))
	})

	t.Run("normal completion", func(t *testing.T) {
		runner := newFakeRunner()
		client := New(withProcessRunner(runner), withSkillInspector(inspector))
		defer client.Close()
		conversation, err := client.Start(context.Background(), request)
		if err != nil {
			t.Fatal(err)
		}
		process := runner.waitForProcess(t)
		path := geminiPolicyPath(t, process.spec)
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("policy missing while process is live: %v", err)
		}
		process.finish(nil)
		_, _ = conversation.Wait(context.Background())
		assertRemovedPolicyPath(t, path)
	})

	t.Run("stop", func(t *testing.T) {
		runner := newFakeRunner()
		client := New(withProcessRunner(runner), withSkillInspector(inspector))
		defer client.Close()
		conversation, err := client.Start(context.Background(), request)
		if err != nil {
			t.Fatal(err)
		}
		process := runner.waitForProcess(t)
		path := geminiPolicyPath(t, process.spec)
		go func() {
			<-process.killCh
			process.finish(errors.New("killed"))
		}()
		if err := conversation.Stop(context.Background(), true); err != nil {
			t.Fatal(err)
		}
		assertRemovedPolicyPath(t, path)
	})

	t.Run("client close", func(t *testing.T) {
		runner := newFakeRunner()
		client := New(withProcessRunner(runner), withSkillInspector(inspector))
		if _, err := client.Start(context.Background(), request); err != nil {
			t.Fatal(err)
		}
		process := runner.waitForProcess(t)
		path := geminiPolicyPath(t, process.spec)
		go func() {
			<-process.killCh
			process.finish(errors.New("killed"))
		}()
		if err := client.Close(); err != nil {
			t.Fatal(err)
		}
		assertRemovedPolicyPath(t, path)
	})

	t.Run("client close during startup", func(t *testing.T) {
		runner := &policyGatedRunner{entered: make(chan CommandSpec, 1)}
		client := New(withProcessRunner(runner), withSkillInspector(inspector))
		startErr := make(chan error, 1)
		go func() {
			_, err := client.Start(context.Background(), request)
			startErr <- err
		}()
		spec := <-runner.entered
		path := geminiPolicyPath(t, spec)
		if err := client.Close(); err != nil {
			t.Fatal(err)
		}
		assertRemovedPolicyPath(t, path)
		if err := <-startErr; !errors.Is(err, ErrStopped) {
			t.Fatalf("Start error = %v, want ErrStopped", err)
		}
	})
}

type capturingFailureRunner struct {
	spec CommandSpec
}

type policyGatedRunner struct {
	entered chan CommandSpec
}

func (r *policyGatedRunner) StartProcess(ctx context.Context, spec CommandSpec) (proc.Process, error) {
	r.entered <- commandSpecSnapshot(spec)
	<-ctx.Done()
	return nil, ctx.Err()
}

func (r *capturingFailureRunner) StartProcess(_ context.Context, spec CommandSpec) (proc.Process, error) {
	r.spec = commandSpecSnapshot(spec)
	return nil, errors.New("captured startup failure")
}

func geminiPolicyPath(t *testing.T, spec CommandSpec) string {
	t.Helper()
	for index, arg := range spec.Args {
		if arg == "--policy" && index+1 < len(spec.Args) {
			return spec.Args[index+1]
		}
	}
	t.Fatalf("Gemini args = %#v, want --policy path", spec.Args)
	return ""
}

func assertRemovedPolicyPath(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temporary policy %q remains: %v", path, err)
	}
}

func TestRequestSnapshotClonesSkillPolicySlices(t *testing.T) {
	t.Parallel()

	req := Request{Skills: SkillPolicy{
		Mode:       SkillModeOnly,
		Skills:     []SkillRef{{Name: "review", Location: "/skills/review/SKILL.md"}},
		ExtraRoots: []string{"/skills/extra"},
	}}
	snapshot := requestSnapshot(req)

	req.Skills.Skills[0].Name = "mutated"
	req.Skills.ExtraRoots[0] = "/mutated"
	if got := snapshot.Skills.Skills[0].Name; got != "review" {
		t.Fatalf("snapshot skill name = %q, want review", got)
	}
	if got := snapshot.Skills.ExtraRoots[0]; got != "/skills/extra" {
		t.Fatalf("snapshot extra root = %q, want /skills/extra", got)
	}
}

func TestInspectSkillsRejectsUnknownProviderAndCanceledContext(t *testing.T) {
	t.Parallel()

	_, err := InspectSkills(context.Background(), SkillInspectionRequest{})
	if !errors.Is(err, ErrUnknownProvider) {
		t.Fatalf("empty provider error = %v, want ErrUnknownProvider", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = InspectSkills(ctx, SkillInspectionRequest{Provider: Codex})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled inspection error = %v, want context.Canceled", err)
	}
}

func TestPublicSkillInspectionMapsInternalProviderDTO(t *testing.T) {
	t.Parallel()

	got := publicSkillInspection(Codex, providerinternal.SkillInspection{
		Command: "codex", Path: "/usr/bin/codex", Version: "1.2.3",
		Support: providerinternal.SkillSupport{
			Catalog:     providerinternal.SkillCatalogPartial,
			DisableAll:  providerinternal.SkillEnforcementUnsupported,
			SelectOnly:  providerinternal.SkillEnforcementModelOnly,
			DisableSome: providerinternal.SkillEnforcementExact,
			ExtraRoots:  true,
			Activity:    providerinternal.SkillActivityNative,
		},
		Skills: []providerinternal.Skill{{
			Name: "review", Description: "Review code", Location: "/skills/review/SKILL.md",
			Origin: "project", Enabled: "enabled", ModelInvocable: "disabled",
		}},
		Diagnostics: []providerinternal.SkillDiagnostic{{Location: "/skills/broken/SKILL.md", Message: "invalid"}},
	})
	want := SkillInspection{
		Provider: Codex, Command: "codex", Path: "/usr/bin/codex", Version: "1.2.3",
		Support: SkillSupport{
			Catalog:     SkillCatalogPartial,
			DisableAll:  SkillEnforcementUnsupported,
			SelectOnly:  SkillEnforcementModelOnly,
			DisableSome: SkillEnforcementExact,
			ExtraRoots:  true,
			Activity:    SkillActivityNative,
		},
		Skills: []Skill{{
			Name: "review", Description: "Review code", Location: "/skills/review/SKILL.md",
			Origin: SkillOriginProject, Enabled: SkillStateEnabled, ModelInvocable: SkillStateDisabled,
		}},
		Diagnostics: []SkillDiagnostic{{Location: "/skills/broken/SKILL.md", Message: "invalid"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("inspection = %#v, want %#v", got, want)
	}
}

func TestInspectSkillsReturnsMissingExecutableError(t *testing.T) {
	t.Parallel()

	_, err := InspectSkills(context.Background(), SkillInspectionRequest{
		Provider:    Codex,
		CommandPath: "a3-codex-that-does-not-exist",
	})
	if err == nil || !strings.Contains(err.Error(), "a3-codex-that-does-not-exist") {
		t.Fatalf("error = %v, want missing executable context", err)
	}
}

func TestBuildCommandWrapsUnsupportedCodexSkillPolicies(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		req  Request
	}{
		{
			name: "unsupported mode",
			req: Request{
				Provider: Codex,
				Skills:   SkillPolicy{Mode: SkillModeNone},
			},
		},
		{
			name: "conflicting native config",
			req: Request{
				Provider:  Codex,
				Skills:    SkillPolicy{ExtraRoots: []string{"/skills/extra"}},
				ExtraArgs: []string{"-c", `skills.config=[]`},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := buildCommand(tt.req)
			if !errors.Is(err, ErrSkillPolicyUnsupported) {
				t.Fatalf("error = %v, want ErrSkillPolicyUnsupported", err)
			}
			if !strings.Contains(err.Error(), "codex") {
				t.Fatalf("error = %v, want provider context", err)
			}
		})
	}
}

func TestStartRejectsUnsupportedCodexExtraRootsBeforeLaunch(t *testing.T) {
	t.Parallel()

	runner := newFakeRunner()
	var inspected SkillInspectionRequest
	client := New(
		withProcessRunner(runner),
		withSkillInspector(func(_ context.Context, req SkillInspectionRequest) (SkillInspection, error) {
			inspected = req
			return SkillInspection{
				Provider: Codex,
				Support:  SkillSupport{ExtraRoots: false},
			}, nil
		}),
	)
	defer client.Close()

	_, err := client.Start(context.Background(), Request{
		Provider:    Codex,
		CommandPath: "/usr/local/bin/codex",
		Workdir:     "/workspace",
		Env:         []string{"CODEX_HOME=/tmp/codex-home"},
		Skills:      SkillPolicy{ExtraRoots: []string{"/skills/extra"}},
	})
	if !errors.Is(err, ErrSkillPolicyUnsupported) {
		t.Fatalf("Start error = %v, want ErrSkillPolicyUnsupported", err)
	}
	if !strings.Contains(err.Error(), "codex") || !strings.Contains(err.Error(), "default") {
		t.Fatalf("Start error = %v, want provider and mode context", err)
	}
	if runner.processCount() != 0 {
		t.Fatalf("launched %d model processes before rejecting policy", runner.processCount())
	}
	wantInspection := SkillInspectionRequest{
		Provider: Codex, CommandPath: "/usr/local/bin/codex", Workdir: "/workspace",
		Env: []string{"CODEX_HOME=/tmp/codex-home"},
	}
	if !reflect.DeepEqual(inspected, wantInspection) {
		t.Fatalf("inspection request = %#v, want %#v", inspected, wantInspection)
	}
}

func TestStartLaunchesInspectedExecutable(t *testing.T) {
	t.Parallel()

	runner := &capturingFailureRunner{}
	client := New(
		withProcessRunner(runner),
		withSkillInspector(func(context.Context, SkillInspectionRequest) (SkillInspection, error) {
			return SkillInspection{
				Provider: Codex,
				Path:     "/resolved/bin/codex",
				Support:  SkillSupport{ExtraRoots: true},
			}, nil
		}),
	)
	defer client.Close()

	_, err := client.Start(context.Background(), Request{
		Provider: Codex,
		Skills:   SkillPolicy{ExtraRoots: []string{"/skills/extra"}},
	})
	if err == nil {
		t.Fatal("Start succeeded, want captured startup failure")
	}
	if got, want := runner.spec.Path, "/resolved/bin/codex"; got != want {
		t.Fatalf("launched executable = %q, want inspected executable %q", got, want)
	}
}

func TestStartRejectsBlankSkillRootsBeforeInspectionOrLaunch(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		root string
	}{
		{name: "empty", root: ""},
		{name: "whitespace", root: " \t"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runner := &capturingFailureRunner{}
			inspected := false
			client := New(
				withProcessRunner(runner),
				withSkillInspector(func(context.Context, SkillInspectionRequest) (SkillInspection, error) {
					inspected = true
					return SkillInspection{
						Provider: Codex,
						Path:     "/resolved/bin/codex",
						Support:  SkillSupport{ExtraRoots: true},
					}, nil
				}),
			)
			defer client.Close()

			_, err := client.Start(context.Background(), Request{
				Provider: Codex,
				Skills:   SkillPolicy{ExtraRoots: []string{tt.root}},
			})
			if err == nil || !strings.Contains(err.Error(), "skill root 0") {
				t.Fatalf("Start error = %v, want blank skill root error", err)
			}
			if inspected {
				t.Fatal("inspected provider before rejecting blank skill root")
			}
			if runner.spec.Path != "" {
				t.Fatalf("launched executable %q before rejecting blank skill root", runner.spec.Path)
			}
		})
	}
}

func TestStartAppliesCodexExtraRootsBeforeStartingThread(t *testing.T) {
	t.Parallel()

	runner := newFakeRunner()
	client := New(
		withProcessRunner(runner),
		withSkillInspector(func(context.Context, SkillInspectionRequest) (SkillInspection, error) {
			return SkillInspection{
				Provider: Codex,
				Support: SkillSupport{
					Catalog:    SkillCatalogComplete,
					ExtraRoots: true,
				},
			}, nil
		}),
	)
	defer client.Close()

	conversation, err := client.Start(context.Background(), Request{
		Provider: Codex,
		Prompt:   "review this",
		Workdir:  "/workspace",
		Skills:   SkillPolicy{ExtraRoots: []string{"/skills/extra"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	process := runner.waitForProcess(t)
	process.stdout.WriteString(`{"id":1,"result":{}}` + "\n")
	waitForRecordedInput(t, process.stdin, `"method":"skills/extraRoots/set"`)
	if strings.Contains(process.stdin.String(), `"method":"thread/start"`) {
		t.Fatalf("thread started before extra roots response: %s", process.stdin.String())
	}

	process.stdout.WriteString(`{"id":2,"result":{}}` + "\n")
	waitForRecordedInput(t, process.stdin, `"method":"thread/start"`)
	process.finish(nil)
	_, _ = conversation.Wait(context.Background())
}

func waitForRecordedInput(t *testing.T, input *recordingWriteCloser, fragment string) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(input.String(), fragment) {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for %q in %q", fragment, input.String())
}

func TestValidateSkillPolicy(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		policy  SkillPolicy
		wantErr string
	}{
		{name: "zero value"},
		{name: "default with extra roots", policy: SkillPolicy{ExtraRoots: []string{"/skills"}}},
		{name: "none", policy: SkillPolicy{Mode: SkillModeNone}},
		{name: "only by name", policy: SkillPolicy{Mode: SkillModeOnly, Skills: []SkillRef{{Name: "review"}}}},
		{name: "only by location", policy: SkillPolicy{Mode: SkillModeOnly, Skills: []SkillRef{{Location: "/skills/review/SKILL.md"}}}},
		{name: "except by name and location", policy: SkillPolicy{Mode: SkillModeExcept, Skills: []SkillRef{{Name: "review", Location: "/skills/review/SKILL.md"}}}},
		{name: "model-only allowance", policy: SkillPolicy{AllowModelOnly: true}},
		{name: "unknown mode", policy: SkillPolicy{Mode: "sometimes"}, wantErr: "mode"},
		{name: "default selects named skills", policy: SkillPolicy{Skills: []SkillRef{{Name: "review"}}}, wantErr: "default"},
		{name: "none selects named skills", policy: SkillPolicy{Mode: SkillModeNone, Skills: []SkillRef{{Name: "review"}}}, wantErr: "none"},
		{name: "none adds roots", policy: SkillPolicy{Mode: SkillModeNone, ExtraRoots: []string{"/skills"}}, wantErr: "none"},
		{name: "only requires a skill", policy: SkillPolicy{Mode: SkillModeOnly}, wantErr: "only"},
		{name: "except requires a skill", policy: SkillPolicy{Mode: SkillModeExcept}, wantErr: "except"},
		{name: "skill requires identity", policy: SkillPolicy{Mode: SkillModeOnly, Skills: []SkillRef{{}}}, wantErr: "skill 0"},
		{name: "whitespace is not identity", policy: SkillPolicy{Mode: SkillModeOnly, Skills: []SkillRef{{Name: " ", Location: "\t"}}}, wantErr: "skill 0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateSkillPolicy(tt.policy)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("validateSkillPolicy() error = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("validateSkillPolicy() error = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
}
