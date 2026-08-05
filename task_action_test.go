// Test overview:
//
// System under test: the reusable GitHub Action metadata and task-runner documentation.
// These tests exercise prompt and task modes, local action installs, task file fields, provider tool options, and autodev workflow examples.
// The suite protects copyable action usage for both direct prompts and task-file driven automation.

package a3_test

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/grafana/a3/pkg/a3"
	"gopkg.in/yaml.v3"
)

const screenshotHelper = "scripts/a3-screenshot"

func TestScreenshotHelperIsExecutable(t *testing.T) {
	info, err := os.Stat(screenshotHelper)
	if err != nil {
		t.Fatalf("stat %s: %v", screenshotHelper, err)
	}
	if info.Mode()&0o111 == 0 {
		t.Fatalf("%s is not executable (mode %v)", screenshotHelper, info.Mode())
	}
}

func TestScreenshotHelperUsesCIReliableFlags(t *testing.T) {
	content := readFile(t, screenshotHelper)
	// These flags are what make headless Chromium work on CI runners; without
	// them agents hit core dumps, D-Bus noise, and /dev/shm renderer crashes.
	for _, want := range []string{
		"--headless=new",
		"--no-sandbox",
		"--disable-dev-shm-usage",
		"--screenshot=",
		"--window-size=",
		"A3_BROWSER",
		"--print-command",
		"DBUS_SESSION_BUS_ADDRESS",
	} {
		if !strings.Contains(content, want) {
			t.Fatalf("%s missing %q", screenshotHelper, want)
		}
	}
}

func TestScreenshotHelperPrintCommandComposesArguments(t *testing.T) {
	out, err := exec.Command(
		"bash", screenshotHelper,
		"--url", "http://localhost:8099/technology/ai-sdk",
		"--out", "evidence/desktop.png",
		"--width", "1280",
		"--height", "800",
		"--print-command",
	).CombinedOutput()
	if err != nil {
		t.Fatalf("run helper: %v\n%s", err, out)
	}
	got := string(out)
	for _, want := range []string{
		"--headless=new",
		"--no-sandbox",
		"--disable-dev-shm-usage",
		"--window-size=1280,800",
		"--screenshot=evidence/desktop.png",
		"http://localhost:8099/technology/ai-sdk",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("print-command output missing %q\ngot: %s", want, got)
		}
	}
}

func TestScreenshotHelperRequiresURLAndOut(t *testing.T) {
	cases := [][]string{
		{"--out", "shot.png", "--print-command"},
		{"--url", "http://x", "--print-command"},
	}
	for _, args := range cases {
		cmd := exec.Command("bash", append([]string{screenshotHelper}, args...)...)
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("expected failure for args %v, got success:\n%s", args, out)
		}
	}
}

func TestActionMetadataSupportsPromptAndTaskModes(t *testing.T) {
	content := readFile(t, "action.yml")
	var metadata map[string]any
	if err := yaml.Unmarshal([]byte(content), &metadata); err != nil {
		t.Fatalf("parse action.yml: %v", err)
	}
	inputs, ok := metadata["inputs"].(map[string]any)
	if !ok {
		t.Fatalf("action.yml missing inputs map")
	}
	for _, input := range []string{"task-file", "provider", "prompt", "prompt-file", "provider-args", "a3-version", "output-log-dir"} {
		if _, ok := inputs[input]; !ok {
			t.Fatalf("action.yml missing input %q", input)
		}
	}
	taskFile, ok := inputs["task-file"].(map[string]any)
	if !ok {
		t.Fatalf("action.yml missing input %q", "task-file")
	}
	if taskFile["required"] == true {
		t.Fatalf("task-file required = true, want optional")
	}
	installProviderTools, ok := inputs["install-provider-tools"].(map[string]any)
	if !ok {
		t.Fatalf("action.yml missing input %q", "install-provider-tools")
	}
	if installProviderTools["default"] != "" {
		t.Fatalf("install-provider-tools default = %v, want empty string", installProviderTools["default"])
	}
	runs, ok := metadata["runs"].(map[string]any)
	if !ok {
		t.Fatalf("action.yml missing runs map")
	}
	if runs["using"] != "composite" {
		t.Fatalf("runs.using = %v, want composite", runs["using"])
	}
	outputs, ok := metadata["outputs"].(map[string]any)
	if !ok {
		t.Fatalf("action.yml missing outputs map")
	}
	for _, output := range []string{"mode", "provider", "output-log-dir", "execution-label"} {
		if _, ok := outputs[output]; !ok {
			t.Fatalf("action.yml missing output %q", output)
		}
	}

	required := []string{
		"name: grafana/a3 agent",
		"description: Run a grafana/a3 agentic prompt or YAML task",
		"task-file:",
		"provider:",
		"prompt:",
		"prompt-file:",
		"provider-args:",
		"a3-version:",
		"output-log-dir:",
		"install-provider-tools:",
		"using: composite",
		"actions/setup-go",
		"actions/setup-node",
		"go install \"github.com/grafana/a3/cmd/a3@${A3_VERSION}\"",
		"Install provider CLI tools",
		"npm install --global @anthropic-ai/claude-code",
		"npm install --global @openai/codex",
		"npm install --global @google/gemini-cli",
		"curl https://cursor.com/install -fsS | bash",
		"sudo install -m 0755 \"$HOME/.local/bin/cursor-agent\" /usr/local/bin/cursor-agent",
		"tools[cursor]=1",
		"cursor|cursor-agent",
		"npm install --global @qwen-code/qwen-code",
		"npm install --global opencode-ai",
		"npm install --global --ignore-scripts @earendil-works/pi-coding-agent",
		"tools[pi]=1",
		"pi|pi-coding-agent",
		"for tool in claude codex gemini cursor qwen opencode pi",
		"task-file cannot be combined with provider, prompt, prompt-file, or provider-args",
		"prompt and prompt-file inputs are mutually exclusive",
		"provider input is required when using prompt or prompt-file",
		"direct prompt mode requires exactly one of prompt or prompt-file",
		"provider_args_count: %s",
		"::group::a3 request",
		"::stop-commands::$stop_token",
		"id: run-a3",
		"mode=%s",
		"provider=%s",
		"output-log-dir=%s",
		"execution-label=%s",
		"execution_label=\"a3: ${provider} process\"",
		"execution_label=\"a3: task run\"",
		"::group::$execution_label",
		"heartbeat_interval: 60s",
		"a3 provider still running after %ss",
		"exit_status: %s",
		"a3 task run --stream-output --output-log-dir \"$output_log_dir\" \"$task_file\"",
		"a3 ask --stream-output \"${o11y_flags[@]}\" --provider \"$provider\" --output-log-dir \"$output_log_dir\" \"${provider_args[@]}\" \"$prompt\"",
		"a3 ask --stream-output \"${o11y_flags[@]}\" --provider \"$provider\" --output-log-dir \"$output_log_dir\" \"${provider_args[@]}\" --prompt-file \"$prompt_file\"",
	}

	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("action.yml missing %q", want)
		}
	}
	if strings.Contains(content, `>> "$GITHUB_PATH"`) {
		t.Fatal("action.yml must not add the Cursor installer directory through GITHUB_PATH")
	}
}

func TestActionInstallsHeadlessBrowserAndScreenshotHelper(t *testing.T) {
	content := readFile(t, "action.yml")
	var metadata map[string]any
	if err := yaml.Unmarshal([]byte(content), &metadata); err != nil {
		t.Fatalf("parse action.yml: %v", err)
	}
	inputs, ok := metadata["inputs"].(map[string]any)
	if !ok {
		t.Fatalf("action.yml missing inputs map")
	}
	installBrowser, ok := inputs["install-browser"].(map[string]any)
	if !ok {
		t.Fatalf("action.yml missing input %q", "install-browser")
	}
	if installBrowser["required"] != false {
		t.Fatalf("install-browser required = %v, want false", installBrowser["required"])
	}
	if installBrowser["default"] != "" {
		t.Fatalf("install-browser default = %v, want empty string", installBrowser["default"])
	}

	required := []string{
		"install-browser:",
		"Install headless browser",
		"A3_INSTALL_BROWSER: ${{ inputs.install-browser }}",
		"apt-get install -y --no-install-recommends chromium-browser",
		// The helper must land on PATH so the agent can call it directly.
		"scripts/a3-screenshot",
		"/usr/local/bin/a3-screenshot",
	}
	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("action.yml missing %q", want)
		}
	}
}

func TestActionInstallsFromBundledActionSource(t *testing.T) {
	content := readFile(t, "action.yml")
	var metadata map[string]any
	if err := yaml.Unmarshal([]byte(content), &metadata); err != nil {
		t.Fatalf("parse action.yml: %v", err)
	}
	inputs, ok := metadata["inputs"].(map[string]any)
	if !ok {
		t.Fatalf("action.yml missing inputs map")
	}
	sourceDir, ok := inputs["source-dir"].(map[string]any)
	if !ok {
		t.Fatalf("action.yml missing input %q", "source-dir")
	}
	description, ok := sourceDir["description"].(string)
	if !ok {
		t.Fatalf("source-dir missing description")
	}
	for _, want := range []string{"override", "GITHUB_ACTION_PATH"} {
		if !strings.Contains(description, want) {
			t.Fatalf("source-dir description %q missing %q", description, want)
		}
	}
	if sourceDir["required"] != false {
		t.Fatalf("source-dir required = %v, want false", sourceDir["required"])
	}
	if sourceDir["default"] != "" {
		t.Fatalf("source-dir default = %v, want empty string", sourceDir["default"])
	}

	required := []string{
		"source-dir:",
		"A3_SOURCE_DIR: ${{ inputs.source-dir }}",
		"GITHUB_ACTION_PATH",
		"install_dir=\"${A3_SOURCE_DIR}\"",
		"[ -d \"${GITHUB_ACTION_PATH}/cmd/a3\" ]",
		"install_dir=\"$GITHUB_ACTION_PATH\"",
		"go install ./cmd/a3",
		// The network install remains only as a last-resort fallback.
		"go install \"github.com/grafana/a3/cmd/a3@${A3_VERSION}\"",
	}
	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("action.yml missing %q", want)
		}
	}
}

func TestActionSupportsO11yLauncherWrapping(t *testing.T) {
	content := readFile(t, "action.yml")
	var metadata map[string]any
	if err := yaml.Unmarshal([]byte(content), &metadata); err != nil {
		t.Fatalf("parse action.yml: %v", err)
	}
	inputs, ok := metadata["inputs"].(map[string]any)
	if !ok {
		t.Fatalf("action.yml missing inputs map")
	}
	for _, input := range []string{"o11y", "o11y-version", "o11y-tags"} {
		if _, ok := inputs[input]; !ok {
			t.Fatalf("action.yml missing input %q", input)
		}
	}

	o11y, ok := inputs["o11y"].(map[string]any)
	if !ok {
		t.Fatalf("action.yml missing input %q", "o11y")
	}
	if o11y["default"] != "false" {
		t.Fatalf("o11y default = %v, want \"false\"", o11y["default"])
	}

	required := []string{
		"o11y:",
		"o11y-version:",
		"A3_O11Y: ${{ inputs.o11y }}",
		"Install agento11y launcher",
		"github.com/grafana/agento11y/plugins/agento11y/cmd/agento11y@${AGENTO11Y_VERSION}",
		"o11y_flags=(--o11y)",
		"A3_O11Y_TAGS: ${{ inputs.o11y-tags }}",
		"o11y_flags+=(--o11y-tag \"$A3_O11Y_TAGS\")",
		"a3 ask --stream-output \"${o11y_flags[@]}\" --provider",
	}
	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("action.yml missing %q", want)
		}
	}
}

func TestTaskRunnerDocsShowCLIActionAndAutodevExamples(t *testing.T) {
	// The GitHub Pages home page (docs/index.md) is a concise table of contents
	// that links out to the detail pages (issue #279), and the README links out
	// to one page per use case (issue #368). The full autodev examples therefore
	// live on task-actions.md and the prompt file, the action workflow snippet on
	// the GitHub Action page, and the `a3 task run` invocation on the CLI page,
	// while the README keeps the autodev behavior summary.
	autodevExamples := []string{
		"a3 task run .a3/tasks/autodev.yaml",
		".a3/tasks/autodev.yaml",
		"uses: grafana/a3@v0.6.0",
		"gh issue list",
		"gh pr list",
		"sub-agents",
		"babysit",
	}
	files := map[string][]string{
		"docs/task-actions.md":   autodevExamples,
		".a3/prompts/autodev.md": autodevExamples,
		"README.md": {
			".a3/tasks/autodev.yaml",
			"gh issue list",
			"gh pr list",
			"sub-agents",
			"babysit",
		},
		"docs/github-action.md": {"uses: grafana/a3@v0.6.0"},
		"docs/cli-usage.md":     {"a3 task run .a3/tasks/autodev.yaml"},
	}

	for file, required := range files {
		content := readFile(t, file)
		for _, want := range required {
			if !strings.Contains(content, want) {
				t.Fatalf("%s missing %q", file, want)
			}
		}
	}
}

func TestTaskRunnerDocsLeadWithPromptActionExamples(t *testing.T) {
	content := readFile(t, "docs/task-actions.md")
	required := []string{
		"prompt-file: .a3/prompts/autodev.md",
		"provider: codex",
		"provider-args: |",
		"--claude-permission-mode",
		"prompt: |",
		"a3 ask --provider codex --prompt-file .a3/prompts/autodev.md",
		"task-file: .a3/tasks/autodev.yaml",
		"structured option",
	}

	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("docs/task-actions.md missing %q", want)
		}
	}
}

func TestTaskRunnerDocsDocumentPromptFiles(t *testing.T) {
	content := readFile(t, "docs/task-actions.md")
	required := []string{
		"prompt_file: ../prompts/autodev.md",
		".a3/prompts/issue-agent.md",
		"relative to the task file",
		"`prompt_file: -` is not",
		"`a3 ask --prompt-file -`",
	}

	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("docs/task-actions.md missing %q", want)
		}
	}
}

func TestTaskRunnerDocsListTaskFileFields(t *testing.T) {
	content := readFile(t, "docs/task-actions.md")
	required := []string{
		"* `provider` (string)",
		"* `prompt` or `prompt_file` (string)",
		"* `workdir` (string)",
		"* `conversation` (string)",
		"* `output_log_dir` (string)",
		"* `args` (list of strings)",
		"* `env` (map)",
	}

	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("docs/task-actions.md missing %q", want)
		}
	}
}

func TestTaskRunnerDocsDocumentActionProviderToolsAndLinks(t *testing.T) {
	content := readFile(t, "docs/task-actions.md")
	required := []string{
		"The action is named `grafana/a3 agent`",
		"grafana/a3",
		"install-provider-tools: codex",
		"install-provider-tools: all",
		"Claude Code",
		"Codex CLI",
		"Gemini CLI",
		"Qwen Code",
		"opencode",
		"Pi",
		"@earendil-works/pi-coding-agent",
		"Provider authentication, API keys, secrets, and workflow permissions",
		"Agent o11y capture",
		"o11y: true",
		"agento11y",
		"provider-neutral assistant",
		"`--raw` instead emits raw",
		"https://fuzzy-carnival-p3vw26j.pages.github.io/",
		"https://github.com/grafana/a3",
		"https://developers.openai.com/codex/cli",
		"https://docs.anthropic.com/en/docs/claude-code",
		"https://developers.google.com/gemini-code-assist/docs/gemini-cli",
		"https://github.com/QwenLM/qwen-code",
		"https://opencode.ai/docs",
		"https://pi.dev/docs/latest/providers",
	}

	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("docs/task-actions.md missing %q", want)
		}
	}
}

func TestTaskRunnerDocsDocumentScreenshotEvidence(t *testing.T) {
	content := readFile(t, "docs/task-actions.md")
	required := []string{
		"## Screenshot evidence",
		"install-browser: chromium",
		"a3-screenshot --url",
		"--out",
		"--print-command",
		"A3_BROWSER",
	}
	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("docs/task-actions.md missing %q", want)
		}
	}
}

func TestTaskRunnerDocsDocumentBundledActionInstall(t *testing.T) {
	content := readFile(t, "docs/task-actions.md")
	required := []string{
		"GITHUB_ACTION_PATH",
		"bundled action source",
		"module download access",
		"source-dir",
	}

	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("docs/task-actions.md missing %q", want)
		}
	}
}

func TestAutodevExampleTaskDocumentsGitHubIssueWorkflow(t *testing.T) {
	content := readFile(t, ".a3/tasks/autodev.yaml")
	prompt := readFile(t, ".a3/prompts/autodev.md")
	req, err := a3.LoadTaskFile(".a3/tasks/autodev.yaml")
	if err != nil {
		t.Fatalf("load autodev example task: %v", err)
	}
	if req.Provider != a3.ProviderCodex {
		t.Fatalf("Provider = %q, want codex", req.Provider)
	}

	required := []string{
		"provider: codex",
		"prompt_file: ../prompts/autodev.md",
	}
	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("autodev example task missing %q", want)
		}
	}

	promptRequired := []string{
		"gh issue list",
		"gh pr list",
		"cluster",
		"sub-agents",
		"worktree",
		"merge",
		"babysit",
	}

	for _, want := range promptRequired {
		if !strings.Contains(prompt, want) {
			t.Fatalf("autodev prompt file missing %q", want)
		}
	}
}

func TestTaskRunnerDocsStayFocused(t *testing.T) {
	files, err := os.ReadDir("docs")
	if err != nil {
		t.Fatalf("read docs: %v", err)
	}

	found := map[string]bool{}
	for _, file := range files {
		if strings.HasSuffix(file.Name(), ".md") {
			found[file.Name()] = true
		}
	}

	for _, want := range []string{"index.md", "api-lifecycle.md", "development.md", "task-actions.md"} {
		if !found[want] {
			t.Fatalf("docs missing %s", want)
		}
	}
}
