// Test overview:
//
// System under test: the README, its GitHub Action, CLI, and Go API sub pages, the generated documentation site, and GitHub Pages configuration.
// These tests exercise README-to-sub-page linking, install-first guidance, provider coverage, issue and PR flow examples, module references, focused docs pages, published logo assets, and theme CSS.
// The suite protects the public documentation contract for installing and operating a3.

package a3_test

import (
	"flag"
	"image"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/grafana/a3/pkg/a3logo"
)

const pagesURL = "https://fuzzy-carnival-p3vw26j.pages.github.io/"

const logoAssetDir = "docs/assets"

// The README is an overview that links out to one page per use case; each page
// owns the detailed guide that used to be inlined in the README.
const (
	actionPage = "docs/github-action.md"
	cliPage    = "docs/cli-usage.md"
	goAPIPage  = "docs/go-api.md"
)

func TestGitHubPagesPublishesGeneratedGoDocs(t *testing.T) {
	config := readFile(t, "docs/_config.yml")
	if !strings.Contains(config, "  - go/index.html") {
		t.Fatal("GitHub Pages header should link to the generated Go API reference")
	}

	index := readFile(t, "docs/go/index.html")
	for _, want := range []string{"Go Documentation Server", "Package a3", "a3.html", "proc.html"} {
		if !strings.Contains(index, want) {
			t.Fatalf("rendered Go API index missing %q", want)
		}
	}

	a3Docs := readFile(t, "docs/go/a3.html")
	for _, want := range []string{
		`<link type="text/css" rel="stylesheet" href="assets/style.css">`,
		`id="pkg-overview"`,
		`id="pkg-index"`,
		`id="Client"`,
		`href="#Client.Enqueue"`,
	} {
		if !strings.Contains(a3Docs, want) {
			t.Fatalf("rendered a3 package documentation missing %q", want)
		}
	}

	cmd := exec.Command("./scripts/gen-go-docs.sh", "--check")
	cmd.Env = append(os.Environ(), "GOCACHE=/tmp/a3-godoc-test-cache")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated Go API docs are stale: %v\n%s", err, out)
	}
}

func TestDocsDoNotContainToolArtifacts(t *testing.T) {
	files, err := filepath.Glob("docs/*.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		content := readFile(t, file)
		if strings.Contains(content, "</content>") {
			t.Fatalf("%s contains a tool output artifact", file)
		}
	}
}

// regenerateLogo rewrites the published logo assets instead of asserting on
// them, which is how a change to pkg/a3logo reaches docs/assets:
//
//	go test . -run TestLogoAssetsMatchGeneratedMark -regenerate-logo
var regenerateLogo = flag.Bool("regenerate-logo", false, "rewrite docs/assets logo PNGs from pkg/a3logo")

func TestLogoAssetsMatchGeneratedMark(t *testing.T) {
	if *regenerateLogo {
		if err := a3logo.WriteAssets(logoAssetDir); err != nil {
			t.Fatalf("regenerate logo assets: %v", err)
		}
	}

	for _, asset := range a3logo.Assets() {
		t.Run(asset.Name, func(t *testing.T) {
			want, err := a3logo.Render(asset.Size, asset.Theme)
			if err != nil {
				t.Fatalf("render %s: %v", asset.Name, err)
			}
			got := decodePNG(t, filepath.Join(logoAssetDir, asset.Name))

			if got.Bounds() != want.Bounds() {
				t.Fatalf("%s covers %v, the generator draws %v", asset.Name, got.Bounds(), want.Bounds())
			}
			// PNG stores straight alpha, so compare what the file can hold
			// rather than the premultiplied pixels the renderer works in.
			for y := want.Bounds().Min.Y; y < want.Bounds().Max.Y; y++ {
				for x := want.Bounds().Min.X; x < want.Bounds().Max.X; x++ {
					stored := color.NRGBAModel.Convert(got.At(x, y))
					rendered := color.NRGBAModel.Convert(want.RGBAAt(x, y))
					if stored != rendered {
						t.Fatalf("%s differs from the generated mark at (%d,%d): got %v want %v\nregenerate with: go test . -run TestLogoAssetsMatchGeneratedMark -regenerate-logo",
							asset.Name, x, y, stored, rendered)
					}
				}
			}
		})
	}
}

func decodePNG(t *testing.T, path string) image.Image {
	t.Helper()

	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	decoded, err := png.Decode(file)
	closeErr := file.Close()
	if err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	if closeErr != nil {
		t.Fatalf("close %s: %v", path, closeErr)
	}
	return decoded
}

func TestReadmeShowsThemeAwareTransparentLogo(t *testing.T) {
	content := readFile(t, "README.md")
	required := []string{
		`<p align="left">`,
		"<picture>",
		`media="(prefers-color-scheme: dark)"`,
		`srcset="docs/assets/a3-logo-dark.png"`,
		`media="(prefers-color-scheme: light)"`,
		`srcset="docs/assets/a3-logo-light.png"`,
		`alt="a3 logo"`,
		`width="160"`,
	}
	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("README logo presentation missing %q", want)
		}
	}

	for _, path := range []string{
		"docs/assets/a3-logo-dark.png",
		"docs/assets/a3-logo-light.png",
	} {
		logo := decodePNG(t, path)

		bounds := logo.Bounds()
		if bounds.Dx() != bounds.Dy() {
			t.Fatalf("%s should use a square canvas, got %dx%d", path, bounds.Dx(), bounds.Dy())
		}
		for _, point := range []struct {
			x int
			y int
		}{
			{x: bounds.Min.X, y: bounds.Min.Y},
			{x: bounds.Max.X - 1, y: bounds.Min.Y},
			{x: bounds.Min.X, y: bounds.Max.Y - 1},
			{x: bounds.Max.X - 1, y: bounds.Max.Y - 1},
		} {
			_, _, _, alpha := logo.At(point.x, point.y).RGBA()
			if alpha != 0 {
				t.Fatalf("%s should have transparent corners", path)
			}
		}
	}
}

func TestLogoIncludesReusableIconSizes(t *testing.T) {
	expectedSizes := map[string]int{
		"docs/assets/a3-icon-32.png":  32,
		"docs/assets/a3-icon-64.png":  64,
		"docs/assets/a3-icon-128.png": 128,
		"docs/assets/a3-icon-256.png": 256,
		"docs/assets/a3-icon-512.png": 512,
	}

	for path, expectedSize := range expectedSizes {
		icon := decodePNG(t, path)

		bounds := icon.Bounds()
		if bounds.Dx() != expectedSize || bounds.Dy() != expectedSize {
			t.Fatalf("%s should be %dx%d, got %dx%d", path, expectedSize, expectedSize, bounds.Dx(), bounds.Dy())
		}
		_, _, _, alpha := icon.At(bounds.Min.X, bounds.Min.Y).RGBA()
		if alpha != 0 {
			t.Fatalf("%s should have a transparent background", path)
		}
	}
}

func TestGitHubActionPageLeadsWithInstallGuide(t *testing.T) {
	content := readFile(t, actionPage)

	actionInstall := indexOrFatal(t, content, "## Install The GitHub Action")
	labelStep := indexOrFatal(t, content, "### 1/4: Create the AGENT label")
	workflowStep := indexOrFatal(t, content, "### 2/4: Add the workflow")
	secretsStep := indexOrFatal(t, content, "### 3/4: Add provider credentials")
	runStep := indexOrFatal(t, content, "### 4/4: Label an issue")

	if !(actionInstall < labelStep && labelStep < workflowStep && workflowStep < secretsStep && secretsStep < runStep) {
		t.Fatalf("%s install guide should be a 1/4 through 4/4 setup flow", actionPage)
	}
}

func TestReadmeLinksSubPagesInsteadOfInliningGuides(t *testing.T) {
	// Issue #368: the GitHub Action, CLI, and Go API guides live on their own
	// pages so the README stays an overview. Each guide must be linked from the
	// README in use-case order, and the detail must sit on the page rather than
	// being duplicated in the README.
	content := readFile(t, "README.md")

	action := indexOrFatal(t, content, "[GitHub Action]("+actionPage+")")
	cli := indexOrFatal(t, content, "[CLI]("+cliPage+")")
	goAPI := indexOrFatal(t, content, "[Go API]("+goAPIPage+")")
	if !(action < cli && cli < goAPI) {
		t.Fatalf("README should link the GitHub Action page before the CLI and Go API pages")
	}

	moved := map[string]string{
		actionPage: "on:\n  issues:\n    types: [labeled]",
		cliPage:    `a3 ask --provider codex "Summarize this repository."`,
		goAPIPage:  "client.Enqueue(ctx, a3.Request",
	}
	for page, marker := range moved {
		if strings.Contains(content, marker) {
			t.Fatalf("README should link %s instead of inlining %q", page, marker)
		}
		if !strings.Contains(readFile(t, page), marker) {
			t.Fatalf("%s missing moved content %q", page, marker)
		}
	}
}

func TestReadmeSubPagesArePublishedAndReachable(t *testing.T) {
	config := readFile(t, "docs/_config.yml")

	for _, page := range []string{actionPage, cliPage, goAPIPage} {
		content := readFile(t, page)
		if _, ok := frontMatterTitle(content); !ok {
			t.Fatalf("%s missing front matter title for the Pages site", page)
		}
		if !strings.Contains(config, "  - "+strings.TrimPrefix(page, "docs/")+"\n") {
			t.Fatalf("docs/_config.yml should list %s in header_pages", page)
		}
	}

	// Splitting the README into sub pages moves links across directories, so
	// every relative link must still resolve from the file that holds it.
	for _, file := range []string{"README.md", "docs/index.md", actionPage, cliPage, goAPIPage} {
		for _, link := range relativeMarkdownLinks(readFile(t, file)) {
			target := filepath.Join(filepath.Dir(file), link)
			if _, err := os.Stat(target); err != nil {
				t.Fatalf("%s links missing path %s: %v", file, link, err)
			}
		}
	}
}

func TestReadmeIntroducesProjectAndLinksUseCases(t *testing.T) {
	content := readFile(t, "README.md")
	description := "a3 runs coding agents from GitHub Actions, a local CLI, or a Go API."
	useCases := []string{
		"[GitHub Action](" + actionPage + ")",
		"[CLI](" + cliPage + ")",
		"[Go API](" + goAPIPage + ")",
	}

	descriptionIndex := indexOrFatal(t, content, description)
	useCasesIndex := indexOrFatal(t, content, "## Use Cases")
	issueFlowIndex := indexOrFatal(t, content, "## Issue And PR Flow")
	if !(descriptionIndex < useCasesIndex && useCasesIndex < issueFlowIndex) {
		t.Fatalf("README should introduce a3, then link its use cases before the rest of the guide")
	}
	for _, useCase := range useCases {
		if !strings.Contains(content, useCase) {
			t.Fatalf("README use cases missing link %q", useCase)
		}
	}
	if strings.Contains(strings.ToLower(content[:useCasesIndex]), "experimental") {
		t.Fatalf("README should not describe a3 as experimental")
	}
}

func TestGitHubActionPageInstallGuideIsCopyable(t *testing.T) {
	content := readFile(t, actionPage)
	required := []string{
		"gh label create AGENT",
		"on:\n  issues:\n    types: [labeled]",
		"github.event.label.name == 'AGENT'",
		"uses: grafana/a3@v0.7.0",
		"provider: claude",
		"install-provider-tools: claude",
		"ANTHROPIC_API_KEY",
		"GH_TOKEN: ${{ github.token }}",
		"provider: codex",
		"install-provider-tools: codex",
		"install-provider-tools: all",
	}

	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("%s install guide missing %q", actionPage, want)
		}
	}
}

func TestDocsExplainWhichActionCodeVersionRuns(t *testing.T) {
	// Two setups run different a3 code, and readers need to tell them apart:
	// this repository dogfoods the checked-out action with `uses: ./` plus
	// `source-dir: ${{ github.workspace }}`, so an AGENT-labelled issue here
	// runs default-branch code, while consuming repositories stay pinned to
	// whatever ref they put after `grafana/a3@`.
	page := readFile(t, actionPage)
	pageRequired := []string{
		"uses: ./",
		"source-dir: ${{ github.workspace }}",
		"default branch",
		"uses: grafana/a3@v0.7.0",
		"pinned",
	}
	for _, want := range pageRequired {
		if !containsWords(page, want) {
			t.Fatalf("%s does not explain which action code runs: missing %q", actionPage, want)
		}
	}

	labelStep := indexOrFatal(t, page, "### 4/4: Label an issue")
	sourceNote := indexOrFatal(t, page, "source-dir: ${{ github.workspace }}")
	providerChoice := indexOrFatal(t, page, "## Choose A Provider")
	if !(labelStep < sourceNote && sourceNote < providerChoice) {
		t.Fatalf("%s should explain the running action code inside the install guide, after the label step", actionPage)
	}

	actions := readFile(t, "docs/task-actions.md")
	actionsRequired := []string{
		"uses: ./",
		"source-dir: ${{ github.workspace }}",
		"default branch",
		"tag, SHA, or branch",
	}
	for _, want := range actionsRequired {
		if !containsWords(actions, want) {
			t.Fatalf("docs/task-actions.md does not explain which action code runs: missing %q", want)
		}
	}
}

func TestGitHubActionPageDocumentsIssueAgentWorkflowWithVaultAuth(t *testing.T) {
	content := readFile(t, actionPage)

	// The primary use case is labelling a GitHub issue so a3 implements it and
	// opens a PR. The action page must document that trigger and the Vault-based
	// Anthropic auth it depends on: the key lives at the repo Vault path
	// /ci/repo/<org>/<repo>/anthropic-api-key (field ANTHROPIC_API_KEY), is
	// fetched with the shared get-vault-secrets action, and the job needs the
	// id-token permission for Vault OIDC.
	required := []string{
		"AGENT",
		"gh label create AGENT",
		"on:\n  issues:\n    types: [labeled]",
		"github.event.label.name == 'AGENT'",
		"uses: grafana/a3@v0.7.0",
		"provider:",
		"install-provider-tools:",
		"get-vault-secrets",
		"anthropic-api-key:ANTHROPIC_API_KEY",
		"vault_instance: dev",
		"/ci/repo/",
		"id-token: write",
	}
	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("%s missing issue-agent workflow detail %q", actionPage, want)
		}
	}
}

func TestGitHubActionPageDocumentsGrafanaVaultSecretSeeding(t *testing.T) {
	content := readFile(t, actionPage)

	credentialsStep := indexOrFatal(t, content, "### 3/4: Add provider credentials")
	seedingStep := indexOrFatal(t, content, "#### Seed the Vault secret")
	labelStep := indexOrFatal(t, content, "### 4/4: Label an issue")
	if !(credentialsStep < seedingStep && seedingStep < labelStep) {
		t.Fatalf("%s should document Vault seeding inside the provider credentials step", actionPage)
	}

	required := []string{
		"deployment_tools",
		"VAULT_INSTANCE=dev",
		"vault-put",
		"ci/repo/{org}/{repo}/anthropic-api-key",
		"ANTHROPIC_API_KEY=@/data/path/to/anthropic-key.txt",
		"$PWD",
		"/data",
		"@/data/<relative-path>",
		"vault-patch",
		"`vault-put` replaces the whole secret",
		"ANTHROPIC_API_KEY=anthropic-api-key:ANTHROPIC_API_KEY",
		"repo path",
		"field",
		"i/o timeout",
		"vault.grafana-dev.net:443",
		"network/VPN/corp connectivity",
		"nc -vz vault.grafana-dev.net 443",
	}
	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("%s missing Vault seeding detail %q", actionPage, want)
		}
	}
}

func TestReadmeShowsIssueAndPullRequestFlowExamples(t *testing.T) {
	content := readFile(t, "README.md")

	required := []string{
		"Claude-backed agent workflow",
		"only for work it actually runs",
		"Example issue title",
		"feat: open an issue during long runs by <a3:claude>",
		"Example pull request title",
		"feat(ci): update agent progress reporting by <a3:claude>",
		"Example comment signature",
		"[<a3:claude>](https://github.com/grafana/a3)\n\nOpened PR #",
		"<a3:claude>",
		"https://github.com/grafana/a3",
		"Closes #",
		"Progress reporting workflow",
		"Files to review",
		"[ci_workflow_test.go](ci_workflow_test.go)",
	}
	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("README missing issue/PR flow example %q", want)
		}
	}

	forbidden := []string{"Change story", "Review links", "Risk notes", "Code Tour", "Code overview"}
	for _, banned := range forbidden {
		if strings.Contains(content, banned) {
			t.Fatalf("README should not use generic PR body wording %q", banned)
		}
	}
}

func TestReadmeDoesNotDescribeMaintainedStatusIssue(t *testing.T) {
	content := readFile(t, "README.md")

	// The agent workflow no longer maintains a singleton update/status issue; it
	// reacts to the issue and updates a single issue comment instead. Keep the
	// documentation from claiming the removed behavior.
	forbidden := []string{
		"singleton status issue",
		"singleton update issue",
		"status issue",
		"a3 agent update",
	}
	for _, banned := range forbidden {
		if strings.Contains(content, banned) {
			t.Fatalf("README still describes a maintained update issue with %q", banned)
		}
	}
}

func TestDocsCoverSupportedCLIProviders(t *testing.T) {
	providerNames := []string{
		"Claude",
		"Codex",
		"Gemini",
		"Cursor",
		"Qwen",
		"opencode",
		"Pi",
	}

	for _, file := range []string{"README.md", actionPage, "docs/index.md"} {
		content := readFile(t, file)
		for _, want := range providerNames {
			if !strings.Contains(content, want) {
				t.Fatalf("%s missing supported provider detail %q", file, want)
			}
		}
	}

	required := []string{
		"A3_GEMINI_BIN",
		"A3_CURSOR_BIN",
		"A3_QWEN_BIN",
		"A3_PI_BIN",
	}
	files := []string{"docs/index.md"}
	for _, file := range files {
		content := readFile(t, file)
		for _, want := range required {
			if !strings.Contains(content, want) {
				t.Fatalf("%s missing supported provider detail %q", file, want)
			}
		}
	}
}

func TestReadmeDocumentsProviderCapabilityMatrix(t *testing.T) {
	content := readFile(t, "README.md")

	for _, want := range []string{
		"## Provider Capability Matrix",
		"| Capability | Claude | Codex | Gemini | Cursor | Qwen | opencode | Pi |",
		"| Ask |",
		"| Text stream |",
		"| Tool activity |",
		"| Conversation resume |",
		"| Model |",
		"| Live input |",
		"| Sandbox |",
		"| Agent o11y |",
		"| Action install |",
		"[1]",
		"[2]",
		"[3]",
	} {
		if !strings.Contains(content, want) {
			t.Fatalf("README capability matrix missing %q", want)
		}
	}
}

func TestDocsDescribePiRPCExecution(t *testing.T) {
	for _, file := range []string{cliPage, "docs/index.md", "docs/api-lifecycle.md", "pkg/a3/README.md"} {
		content := readFile(t, file)
		if !strings.Contains(content, "JSONL RPC") {
			t.Fatalf("%s does not describe Pi JSONL RPC execution", file)
		}
		if strings.Contains(content, "Pi requests use the CLI's one-shot `--print` mode") || strings.Contains(content, "Pi runs one-shot prompts through `pi --print`") {
			t.Fatalf("%s still describes the retired Pi --print transport", file)
		}
	}
}

func TestDocsWarnThatPiOutputLogsContainRawRPCData(t *testing.T) {
	for _, file := range []string{cliPage, "docs/api-lifecycle.md", "docs/task-actions.md", "pkg/a3/README.md"} {
		content := readFile(t, file)
		if !strings.Contains(content, "raw RPC JSONL") {
			t.Fatalf("%s does not describe sensitive Pi RPC output logs", file)
		}
	}
}

func TestDocsLinkProviderAuthDocs(t *testing.T) {
	// Operators need to know where each provider's credentials come from. Both
	// the GitHub Action page's "Choose A Provider" table and the docs site
	// providers section must link to the third-party authentication docs for
	// every provider so a reader can follow a link straight to the right
	// sign-in or API-key page.
	authLinks := map[string]string{
		"Claude":   "https://docs.claude.com/en/docs/claude-code/setup",
		"Codex":    "https://github.com/openai/codex",
		"Gemini":   "https://github.com/google-gemini/gemini-cli",
		"Qwen":     "https://github.com/QwenLM/qwen-code",
		"opencode": "https://opencode.ai/docs",
		"Pi":       "https://pi.dev/docs/latest/providers",
	}

	for _, file := range []string{actionPage, "docs/index.md"} {
		content := readFile(t, file)
		for provider, link := range authLinks {
			if !strings.Contains(content, link) {
				t.Fatalf("%s missing %s auth docs link %q", file, provider, link)
			}
		}
	}
}

func TestDocsUseAgentWorkExecutionPositioning(t *testing.T) {
	readme := readFile(t, "README.md")
	if !strings.Contains(readme, "# a3") {
		t.Fatalf("README should use short lowercase project title")
	}

	files := []string{
		"docs/index.md",
	}
	required := []string{
		"execute agent work",
		"one CLI and Go API",
		"local CLI",
		"task files",
		"GitHub Actions",
	}

	readmeRequired := []string{
		"GitHub Action",
		"AGENT label",
		"provider",
		"secrets",
		".a3/prompts/issue-agent.md",
		".a3/prompts/autodev.md",
		"local CLI",
		"Go API",
	}
	for _, want := range readmeRequired {
		if !containsWords(readme, want) {
			t.Fatalf("README missing install-first positioning %q", want)
		}
	}
	if strings.Contains(readme, "Agent Abstraction API") {
		t.Fatalf("README should not lead with old generic abstraction positioning")
	}

	for _, file := range files {
		content := readFile(t, file)
		for _, want := range required {
			if !containsWords(content, want) {
				t.Fatalf("%s missing agent work positioning %q", file, want)
			}
		}
		if strings.Contains(content, "Agent Abstraction API") {
			t.Fatalf("%s should not lead with old generic abstraction positioning", file)
		}
	}

	config := readFile(t, "docs/_config.yml")
	if !strings.Contains(config, "title: a3\n") {
		t.Fatalf("docs config should use short lowercase site title")
	}
	if strings.Contains(config, "title: A3") {
		t.Fatalf("docs config should not use all-caps site title")
	}

	index := readFile(t, "docs/index.md")
	install := indexOrFatal(t, index, "## Install The GitHub Action")
	cli := indexOrFatal(t, index, "## CLI Usage")
	if install > cli {
		t.Fatalf("docs index should lead with the GitHub Action install before CLI usage")
	}
	title, ok := frontMatterTitle(index)
	if !ok {
		t.Fatalf("docs index missing front matter title")
	}
	if title != "a3" {
		t.Fatalf("docs index title = %q, want %q", title, "a3")
	}
}

func TestDocsReferenceGeneratedGitHubPagesURL(t *testing.T) {
	files := []string{
		"README.md",
		"docs/development.md",
	}

	for _, file := range files {
		content := readFile(t, file)
		required := []string{
			pagesURL,
			"GitHub Pages",
		}

		for _, want := range required {
			if !strings.Contains(content, want) {
				t.Fatalf("%s missing documentation reference %q", file, want)
			}
		}

		if strings.Contains(content, "https://grafana.github.io/a3/") {
			t.Fatalf("%s still assumes the public /a3 GitHub Pages URL", file)
		}
	}
}

func TestPagesConfigUsesGeneratedGitHubPagesRootURL(t *testing.T) {
	config := readFile(t, "docs/_config.yml")

	if !strings.Contains(config, "url: https://fuzzy-carnival-p3vw26j.pages.github.io\n") {
		t.Fatalf("docs config missing generated Pages host")
	}
	if strings.Contains(config, "baseurl: /a3") {
		t.Fatalf("docs config should not assume a project Pages /a3 baseurl")
	}
	if strings.Contains(config, "https://grafana.github.io") {
		t.Fatalf("docs config still references the public GitHub Pages host")
	}
}

func TestDevelopmentDocsExplainAgentPublishedGoTestsCheck(t *testing.T) {
	content := readFile(t, "docs/development.md")

	// Agent-created pull requests publish a required `Go tests` check from the
	// agent workflow after running the same test commands a contributor runs
	// locally. The development guide must explain that surface so reviewers know
	// the check name, its required status, and that it mirrors `go test ./...`.
	required := []string{
		"`Go tests`",
		"required",
		"agent workflow",
		"go test ./...",
	}

	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("docs/development.md missing agent Go tests check note %q", want)
		}
	}
}

func TestDocsExamplesOmitDefaultWorkdir(t *testing.T) {
	files := []string{
		"README.md",
		goAPIPage,
		"docs/api-lifecycle.md",
		"docs/index.md",
	}

	for _, file := range files {
		content := readFile(t, file)
		if strings.Contains(content, `Workdir:  "."`) || strings.Contains(content, `Workdir:      "."`) {
			t.Fatalf("%s should omit Workdir when it only restates the default", file)
		}
	}
}

func TestRepositoryReferencesUseRenamedModulePath(t *testing.T) {
	oldModulePath := "github.com/grafana/" + "exp-" + "a3"
	files := []string{
		"go.mod",
		"README.md",
		actionPage,
		cliPage,
		goAPIPage,
		"docs/api-lifecycle.md",
		"docs/index.md",
		"cmd/a3/main.go",
		"cmd/a3/main_test.go",
	}

	for _, file := range files {
		content := readFile(t, file)
		if strings.Contains(content, oldModulePath) {
			t.Fatalf("%s still references old module path", file)
		}
	}

	goMod := readFile(t, "go.mod")
	if !strings.Contains(goMod, "module github.com/grafana/a3\n") {
		t.Fatalf("go.mod missing renamed module path")
	}

	readme := readFile(t, "README.md")
	if !strings.Contains(readme, "github.com/grafana/a3/pkg/a3") {
		t.Fatalf("README missing renamed package path")
	}
}

func TestClientQueueDocsCoverBatchUsage(t *testing.T) {
	page := readFile(t, goAPIPage)
	pageRequired := []string{
		"client.Enqueue(ctx",
		"a3.WithMaxConcurrent(4)",
		"a3.ErrQueueFull",
		"output order is not guaranteed",
		"Request.Conversation` is preserved",
	}
	for _, want := range pageRequired {
		if !strings.Contains(page, want) {
			t.Fatalf("%s missing pool docs detail %q", goAPIPage, want)
		}
	}

	api := readFile(t, "docs/api-lifecycle.md")
	apiRequired := []string{
		"Client queue",
		"WithMaxConcurrent",
		"durable `Process` immediately",
		"preserves `Request.Conversation`",
		"ErrQueueFull",
		"1000 waiting processes",
	}
	for _, want := range apiRequired {
		if !strings.Contains(api, want) {
			t.Fatalf("API docs missing pool detail %q", want)
		}
	}

	index := readFile(t, "docs/index.md")
	for _, want := range []string{"Enqueue", "batches with bounded concurrency"} {
		if !strings.Contains(index, want) {
			t.Fatalf("docs index should mention the client queue for batches, missing %q", want)
		}
	}
}

func TestMigrationDocsCoverUnifiedClientAndStream(t *testing.T) {
	content := readFile(t, "docs/migration.md")

	for _, want := range []string{
		"after `v0.2.1`",
		"`Client.Enqueue` replaces `Client.Start`",
		"`Client.EnqueueCommand` replaces `Client.StartCommand`",
		"`Pool`",
		"one ordered `Process.Stream`",
		"`ProcessEvent`, `TextEvent`, and `ActivityEvent`",
		"`Result.Message`",
		"`Request.ConversationID` has been renamed back to `Request.Conversation`",
		"`Stop(ctx, force)`",
		"`a3 task run` remains supported",
	} {
		if !strings.Contains(content, want) {
			t.Fatalf("migration guide missing current API change %q", want)
		}
	}
}

func TestDesignPlansDescribeCurrentProviderSurface(t *testing.T) {
	masterplan := readFile(t, "plans/masterplan.md")
	for _, provider := range []string{"Claude", "Codex", "Gemini", "Cursor", "Qwen", "opencode", "Pi"} {
		if !strings.Contains(masterplan, provider) {
			t.Fatalf("master plan missing provider %q", provider)
		}
	}
	for _, stale := range []string{
		"Codex exec/resume command args",
		"First-class production providers are Claude, Codex, and opencode",
	} {
		if strings.Contains(masterplan, stale) {
			t.Fatalf("master plan contains stale design statement %q", stale)
		}
	}

	trimming := readFile(t, "plans/trimming-for-github-action.md")
	for _, want := range []string{"exp/examples/ai-ui/", "opencode, Pi, and testecho"} {
		if !strings.Contains(trimming, want) {
			t.Fatalf("trimming plan missing current project surface %q", want)
		}
	}
	if strings.Contains(trimming, "86 files") {
		t.Fatal("trimming plan contains a stale tracked-file count")
	}
}

func TestReadmeDoesNotLinkDeletedAgentBranches(t *testing.T) {
	content := readFile(t, "README.md")
	if strings.Contains(content, "/blob/agent/") {
		t.Fatal("README links a short-lived agent branch instead of a durable path")
	}
}

func TestDocsSiteKeepsOnlyFocusedMarkdownPages(t *testing.T) {
	files, err := filepath.Glob("docs/*.md")
	if err != nil {
		t.Fatalf("glob docs markdown: %v", err)
	}

	want := []string{
		"docs/api-lifecycle.md",
		cliPage,
		"docs/development.md",
		actionPage,
		goAPIPage,
		"docs/index.md",
		"docs/migration.md",
		"docs/task-actions.md",
	}

	if strings.Join(files, "\n") != strings.Join(want, "\n") {
		t.Fatalf("docs markdown pages = %v, want %v", files, want)
	}
}

func TestDocsIndexCoversFocusedProjectGuide(t *testing.T) {
	doc, err := os.ReadFile("docs/index.md")
	if err != nil {
		t.Fatalf("read docs index: %v", err)
	}

	content := string(doc)
	required := []string{
		"CLI Usage",
		"Providers",
		"API and lifecycle",
		"Development and testing",
	}

	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("docs index missing %q", want)
		}
	}

	removedGuideLinks := []string{
		"install.md",
		"cli.md",
		"providers.md",
		"state-processes.md",
		"branch-protection.md",
	}
	for _, removed := range removedGuideLinks {
		if strings.Contains(content, removed) {
			t.Fatalf("docs index still links removed guide %q", removed)
		}
	}
}

func TestDocsIndexPutsGoAPIBeforeGuideList(t *testing.T) {
	content := readFile(t, "docs/index.md")

	api := indexOrFatal(t, content, "## Go API")
	guides := indexOrFatal(t, content, "## Focused References")

	if api > guides {
		t.Fatalf("docs index should put Go API content before focused reference links")
	}
}

func TestDocsIndexLeadsWithGoAPIHighInFlow(t *testing.T) {
	content := readFile(t, "docs/index.md")

	install := indexOrFatal(t, content, "## Install The GitHub Action")
	goAPI := indexOrFatal(t, content, "## Go API")
	cli := indexOrFatal(t, content, "## CLI Usage")

	if !(install < goAPI && goAPI < cli) {
		t.Fatalf("docs index should present the Go API high in the flow, after the action install but before CLI usage")
	}
}

func TestDocsIndexGoAPICoversCoreFeatures(t *testing.T) {
	content := readFile(t, "docs/index.md")
	section := goAPISection(t, content)

	required := []string{
		"go get github.com/grafana/a3/pkg/a3",
		"client.Ask",
		"Client.Enqueue",
		"Stream(ctx)",
		"Input()",
		"ProcessHandler",
		"batches with bounded concurrency",
		"EncodeConversation",
		"Stop(ctx, force)",
	}
	for _, want := range required {
		if !strings.Contains(section, want) {
			t.Fatalf("docs index Go API section missing %q", want)
		}
	}
}

func TestDocsIndexLeadsWithSimpleTableOfContents(t *testing.T) {
	// Issue #279: the GitHub Pages home page should read as a simple explainer
	// plus a table of contents that links out to the detail pages, instead of
	// inlining every long code block. A short "## Contents" section must come
	// before the detailed sections and link to each focused subpage, and the
	// home page must no longer duplicate the full Action workflow YAML or the
	// full Go example that already live on the README and detail pages.
	content := readFile(t, "docs/index.md")

	contents := indexOrFatal(t, content, "## Contents")
	install := indexOrFatal(t, content, "## Install The GitHub Action")
	if contents > install {
		t.Fatalf("docs index should lead with the table of contents before the detail sections")
	}

	end := strings.Index(content[contents:], "\n## ")
	if end < 0 {
		t.Fatalf("docs index table of contents should be followed by a detail section")
	}
	toc := content[contents : contents+end]
	for _, page := range []string{"api-lifecycle.md", "task-actions.md", "development.md"} {
		if !strings.Contains(toc, page) {
			t.Fatalf("docs index table of contents missing link to %q", page)
		}
	}

	inlined := map[string]string{
		"the full Action workflow YAML": "on:\n  issues:\n    types: [labeled]",
		"the full Go client example":    "result, err := client.Ask",
	}
	for what, marker := range inlined {
		if strings.Contains(content, marker) {
			t.Fatalf("docs index should link out instead of inlining %s", what)
		}
	}
}

func goAPISection(t *testing.T, content string) string {
	t.Helper()

	start := indexOrFatal(t, content, "## Go API")
	rest := content[start+len("## Go API"):]
	if next := strings.Index(rest, "\n## "); next >= 0 {
		return rest[:next]
	}
	return rest
}

func TestPagesFooterLinksToGrafanaAILogo(t *testing.T) {
	// Minima's default footer repeats the site title and prints the site
	// description ("Documentation for running agent CLIs through one Go
	// interface"), which reads as cluttered boilerplate. Override it with a
	// clean footer whose only content is the Grafana AI logo linking to
	// grafana.ai, matching the sibling grafana.ai project's footer.
	footer := readFile(t, "docs/_includes/footer.html")

	if !strings.Contains(footer, `href="https://grafana.ai"`) {
		t.Fatalf("footer should link to grafana.ai")
	}
	if !strings.Contains(footer, "<svg") {
		t.Fatalf("footer should render the Grafana AI logo as inline SVG")
	}
	if !strings.Contains(footer, "Grafana AI") {
		t.Fatalf("footer should label the logo as Grafana AI")
	}

	// The cluttered minima boilerplate must be gone: no repeated site title
	// heading and no site description paragraph.
	for _, unwanted := range []string{
		"site.description",
		"footer-heading",
		"site.title",
	} {
		if strings.Contains(footer, unwanted) {
			t.Fatalf("footer should drop minima boilerplate %q", unwanted)
		}
	}
}

func TestPagesFooterStyleIsThemeAware(t *testing.T) {
	stylesheet := readFile(t, "docs/assets/main.scss")

	// The custom footer must style its brand link from the semantic theme
	// tokens so the Grafana AI logo stays legible in both colour schemes.
	rule := stylesheetRule(t, stylesheet, ".site-footer")
	if !strings.Contains(rule, "var(--color-border)") {
		t.Fatalf(".site-footer rule should draw its divider from the theme border token")
	}
}

func TestPagesDocsUseAppleLikeTheme(t *testing.T) {
	config := readFile(t, "docs/_config.yml")
	if !strings.Contains(config, "theme: minima") {
		t.Fatalf("docs config should keep GitHub Pages-compatible minima theme")
	}

	stylesheet := readFile(t, "docs/assets/main.scss")
	required := []string{
		// Keep building on the GitHub Pages-compatible minima base.
		"@import \"minima\"",
		// Apple leans on the San Francisco system font stack, so the body must
		// open with -apple-system / BlinkMacSystemFont before any fallback.
		"-apple-system",
		"BlinkMacSystemFont",
		"\"SF Pro Display\"",
		// Apple's signature accent blue drives links and call-to-action chrome.
		"#0071e3",
		// The translucent, blurred "frosted glass" navigation bar is one of the
		// most recognisable Apple website elements.
		"backdrop-filter",
	}
	for _, want := range required {
		if !strings.Contains(stylesheet, want) {
			t.Fatalf("docs stylesheet missing %q", want)
		}
	}

	// The Apple aesthetic is built on a large, tightly tracked headline. The
	// home/site title must use a negative letter-spacing to read like Apple's
	// display typography rather than the default minima heading.
	if !strings.Contains(stylesheet, "letter-spacing: -") {
		t.Fatalf("docs stylesheet should track headlines tightly with negative letter-spacing")
	}
}

func TestPagesDocsUseReadableWidthAndWeight(t *testing.T) {
	stylesheet := readFile(t, "docs/assets/main.scss")

	wrapper := stylesheetRule(t, stylesheet, ".wrapper")
	for _, want := range []string{"max-width: 1120px;", "padding-left: 32px;", "padding-right: 32px;"} {
		if !strings.Contains(wrapper, want) {
			t.Fatalf("wrapper rule missing %q", want)
		}
	}

	body := stylesheetRule(t, stylesheet, "body")
	for _, want := range []string{"font-size: 19px;", "font-weight: 450;"} {
		if !strings.Contains(body, want) {
			t.Fatalf("body rule missing %q", want)
		}
	}

	// Readable body copy needs generous vertical rhythm and comfortable space
	// between paragraphs, so the prose does not feel cramped.
	paragraph := stylesheetRule(t, stylesheet, ".post-content p")
	for _, want := range []string{"line-height: 1.75;", "margin-bottom: 24px;"} {
		if !strings.Contains(paragraph, want) {
			t.Fatalf("paragraph rule missing %q", want)
		}
	}

	// The floating content cards get extra breathing room around the prose.
	for _, selector := range []string{".post-content,\n.home"} {
		rule := stylesheetRule(t, stylesheet, selector)
		if !strings.Contains(rule, "padding: 56px;") {
			t.Fatalf("%q rule should pad the content card with 56px, got %q", selector, rule)
		}
	}
}

func TestPagesDocsCodeClearsInheritedThemeBackground(t *testing.T) {
	stylesheet := readFile(t, "docs/assets/main.scss")

	// Minima's base stylesheet paints inline code and pre blocks with a light
	// (#eef) background. The dark theme recolours code text to a near-white
	// tone, so leaving that light box in place hides the text entirely. Both
	// rules must explicitly clear the inherited background to transparent
	// (never repaint it with a colour) so code stays readable and subtle in
	// both colour schemes.
	for _, selector := range []string{"code", "pre,\npre code"} {
		rule := stylesheetRule(t, stylesheet, selector)

		if !strings.Contains(rule, "background: transparent;") {
			t.Fatalf("%q rule should clear the inherited theme background to transparent", selector)
		}

		for _, line := range strings.Split(rule, "\n") {
			trimmed := strings.TrimSpace(line)
			if !strings.HasPrefix(trimmed, "background") {
				continue
			}
			if !strings.Contains(trimmed, "transparent") && !strings.Contains(trimmed, "none") {
				t.Fatalf("%q rule should stay backgroundless, found %q", selector, trimmed)
			}
		}
	}
}

func TestPagesDocsTablesUseThemeAwareBackgrounds(t *testing.T) {
	stylesheet := readFile(t, "docs/assets/main.scss")

	// Minima's base stylesheet paints tables for a light page: zebra-striped
	// even rows and the header cells get fixed light-grey backgrounds and the
	// body text is a fixed dark grey. On the dark surface those light boxes
	// read as strange bright blocks and the dark text is unreadable. The table
	// rules must drive their colours from the semantic theme tokens so they
	// adapt to both colour schemes instead of repainting a fixed light tone.
	tableRules := map[string]string{
		"table th":                 "var(--color-table-header-bg)",
		"table tr:nth-child(even)": "var(--color-table-zebra-bg)",
	}
	for selector, wantBackground := range tableRules {
		rule := stylesheetRule(t, stylesheet, selector)
		if !strings.Contains(rule, wantBackground) {
			t.Fatalf("%q rule should paint its background with %s, got %q", selector, wantBackground, rule)
		}
		for _, line := range strings.Split(rule, "\n") {
			trimmed := strings.TrimSpace(line)
			if !strings.HasPrefix(trimmed, "background") {
				continue
			}
			if strings.Contains(trimmed, "#") {
				t.Fatalf("%q rule should not hardcode a colour, found %q", selector, trimmed)
			}
		}
	}

	// Each table token must be defined for both colour schemes: once in the
	// light-theme :root defaults and again inside the prefers-color-scheme:
	// dark override. Otherwise the token resolves to a single fixed tone.
	for _, token := range []string{"--color-table-header-bg", "--color-table-zebra-bg"} {
		if got := strings.Count(stylesheet, token+":"); got < 2 {
			t.Fatalf("token %s should be defined for both light and dark schemes, found %d definitions", token, got)
		}
	}
}

func TestPagesDocsDoNotDuplicateFrontMatterTitles(t *testing.T) {
	files, err := filepath.Glob("docs/*.md")
	if err != nil {
		t.Fatalf("glob docs markdown: %v", err)
	}

	for _, file := range files {
		content := readFile(t, file)
		title, ok := frontMatterTitle(content)
		if !ok {
			continue
		}

		heading, ok := firstMarkdownHeading(content)
		if !ok {
			continue
		}
		if strings.EqualFold(title, heading) {
			t.Fatalf("%s duplicates front matter title as first markdown heading %q", file, heading)
		}
	}
}

func TestPackageA3ReadmeLeadsHighLevelThenDetail(t *testing.T) {
	content := readFile(t, "pkg/a3/README.md")

	title := indexOrFatal(t, content, "# a3")
	overview := indexOrFatal(t, content, "## Overview")
	quickStart := indexOrFatal(t, content, "## Quick start")
	coreTypes := indexOrFatal(t, content, "## Core types")

	if !(title < overview && overview < quickStart && quickStart < coreTypes) {
		t.Fatalf("package README should read high level first (title, overview, quick start) before detailed core types")
	}

	// The overview section must explain the package before any code, and the
	// detailed reference must come after the quick start.
	for _, want := range []string{"coding agents", "github.com/grafana/a3/pkg/a3"} {
		if !strings.Contains(content[overview:quickStart], want) {
			t.Fatalf("package README overview missing high-level detail %q", want)
		}
	}
}

func TestPackageA3ReadmeCoversCoreAPI(t *testing.T) {
	content := readFile(t, "pkg/a3/README.md")

	required := []string{
		"go get github.com/grafana/a3/pkg/a3",
		"Client",
		"Request",
		"Process",
		"Result",
		"ProcessHandler",
		"client.Ask",
		"Client.Enqueue",
		"Stream(ctx)",
		"Input()",
		"EncodeConversation",
		"WithMaxConcurrent",
	}
	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("package README missing core API detail %q", want)
		}
	}
}

func TestPackageA3HasPackageDocComment(t *testing.T) {
	content := readFile(t, "pkg/a3/doc.go")

	if !strings.HasPrefix(content, "// Package a3 ") {
		t.Fatalf("pkg/a3/doc.go should start with a Go package doc comment for package a3")
	}
	if !strings.Contains(content, "\npackage a3\n") {
		t.Fatalf("pkg/a3/doc.go should declare package a3")
	}

	// The package comment should explain the package high level and point at the
	// richer README, mirroring the README's layered structure.
	for _, want := range []string{"coding agents", "README"} {
		if !strings.Contains(content, want) {
			t.Fatalf("pkg/a3 package doc comment missing %q", want)
		}
	}
}

func TestAIUIHasOneCanonicalPackageDocComment(t *testing.T) {
	doc := readFile(t, "pkg/a3/ai-ui/doc.go")
	if !strings.HasPrefix(doc, "// Package aiui ") {
		t.Fatal("pkg/a3/ai-ui/doc.go should own the package documentation")
	}

	message := readFile(t, "pkg/a3/ai-ui/message.go")
	if strings.HasPrefix(message, "// Package aiui ") {
		t.Fatal("message.go duplicates the canonical aiui package documentation")
	}
}

func TestAIUIReadmeCoversPublicWorkflowsAndOptions(t *testing.T) {
	content := readFile(t, "pkg/a3/ai-ui/README.md")
	for _, want := range []string{
		"NewHandler", "ServeChat", "DecodeMessage", "PipeStream",
		"NamedData", "FinishMetadata", "InitialData", "PublicError",
		"MessageID", "TextPartID", "UserMetadata", "DefaultChatTransport",
		"@ai-sdk/react", "@ai-sdk/svelte",
	} {
		if !strings.Contains(content, want) {
			t.Fatalf("ai-ui README missing public workflow or option %q", want)
		}
	}
}

func TestDocsDescribeProcessLifecycleEvents(t *testing.T) {
	lifecycle := readFile(t, "docs/api-lifecycle.md")
	for _, want := range []string{
		"three provider-neutral event types",
		"`ProcessEvent`",
		"queued → running → completed | failed | stopped",
		"queued → failed | stopped",
		"State and `ExitCode` are independent",
		"terminal `ProcessEvent` is the final item before stream closure",
		"uncanceled",
		"every provider and `EnqueueCommand`",
		"same internal lifecycle events",
		"returns only the `Result`",
		"fails before admission",
	} {
		if !containsWords(lifecycle, want) {
			t.Fatalf("docs/api-lifecycle.md missing process lifecycle detail %q", want)
		}
	}
	for _, row := range []string{
		"| `queued` | `0` | `0` | `-1` |",
		"| `running` | actual | actual or `0` when unavailable | `-1` |",
		"| `completed` | last known | last known | normally `0` |",
		"| `failed` | last known, or `0` if startup failed | last known, or `0` | provider exit code or `-1` |",
		"| `stopped` | last known, or `0` if stopped while queued | last known, or `0` | exit code or `-1` |",
	} {
		if !strings.Contains(lifecycle, row) {
			t.Fatalf("docs/api-lifecycle.md missing process lifecycle value row %q", row)
		}
	}

	for file, required := range map[string][]string{
		"pkg/a3/README.md":  {"ProcessEvent", "terminal event", "Ask"},
		"docs/go-api.md":    {"case a3.ProcessEvent:", "ProcessStateRunning", "terminal lifecycle event"},
		"docs/migration.md": {"ProcessEvent", "three concrete implementations", "terminal event"},
	} {
		content := readFile(t, file)
		for _, want := range required {
			if !strings.Contains(content, want) {
				t.Fatalf("%s missing process lifecycle detail %q", file, want)
			}
		}
	}
}

func TestDocsDescribeProcessCapabilitiesAndAgentInterrupts(t *testing.T) {
	for file, required := range map[string][]string{
		"README.md": {
			"Agent interrupt",
			"Codex and Pi",
		},
		"pkg/a3/README.md": {
			"process.Supports.Interrupt",
			"process.InterruptAgent(ctx)",
			"ErrInterruptUnsupported",
		},
		"docs/api-lifecycle.md": {
			"ProcessSupport",
			"Supports.Interrupt",
			"Supports.Input",
			"InterruptAgent(ctx)",
			"ErrInterruptUnsupported",
			"ErrInterruptUnavailable",
			"Codex and Pi",
			"EnqueueCommand",
		},
		"docs/go-api.md": {
			"process.Supports.Interrupt",
			"process.InterruptAgent(ctx)",
		},
	} {
		content := readFile(t, file)
		for _, want := range required {
			if !strings.Contains(content, want) {
				t.Fatalf("%s missing process capability detail %q", file, want)
			}
		}
	}
}

func TestAIUIReadmeDocumentsProcessData(t *testing.T) {
	content := readFile(t, "pkg/a3/ai-ui/README.md")
	for _, want := range []string{
		"`data-process`",
		`"state": "running"`,
		`"provider": "codex"`,
		`"supports": {`,
		`"interrupt": true`,
		`"input": false`,
		`"pid": 43122`,
		`"pgid": 43122`,
		`"exitCode": -1`,
		`"time": "2026-08-04T22:00:00Z"`,
		"host-local",
		"short-lived",
		"durable A3 process ID",
		"reserves `process`",
		"finishReason",
		"ProcessStateStopped",
	} {
		if !strings.Contains(content, want) {
			t.Fatalf("ai-ui README missing process data detail %q", want)
		}
	}
}

func TestDocsHomePageLinksToPackageReadmeNearTop(t *testing.T) {
	content := readFile(t, "docs/index.md")

	link := indexOrFatal(t, content, "pkg/a3/README.md")
	contents := indexOrFatal(t, content, "## Contents")
	if link > contents {
		t.Fatalf("docs home page should link to the pkg/a3 README near the top, before the table of contents")
	}
}

func indexOrFatal(t *testing.T, content, want string) int {
	t.Helper()

	index := strings.Index(content, want)
	if index < 0 {
		t.Fatalf("content missing %q", want)
	}
	return index
}

var markdownLink = regexp.MustCompile(`\]\(([^)\s]+)\)`)

// relativeMarkdownLinks returns the repository paths a markdown document links
// to, dropping external URLs and same-page anchors.
func relativeMarkdownLinks(content string) []string {
	var paths []string
	for _, match := range markdownLink.FindAllStringSubmatch(content, -1) {
		target := match[1]
		if strings.HasPrefix(target, "#") || strings.Contains(target, "://") || strings.HasPrefix(target, "mailto:") {
			continue
		}
		if anchor := strings.Index(target, "#"); anchor >= 0 {
			target = target[:anchor]
		}
		if target == "" {
			continue
		}
		paths = append(paths, target)
	}
	return paths
}

func readFile(t *testing.T, name string) string {
	t.Helper()

	content, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(content)
}

func containsWords(content, want string) bool {
	return strings.Contains(strings.Join(strings.Fields(content), " "), want)
}

func stylesheetRule(t *testing.T, stylesheet, selector string) string {
	t.Helper()

	start := strings.Index(stylesheet, selector+" {\n")
	if start < 0 {
		t.Fatalf("stylesheet missing %q rule", selector)
	}

	contentStart := start + len(selector+" {\n")
	contentEnd := strings.Index(stylesheet[contentStart:], "\n}")
	if contentEnd < 0 {
		t.Fatalf("stylesheet has unterminated %q rule", selector)
	}

	return stylesheet[contentStart : contentStart+contentEnd]
}

func frontMatterTitle(content string) (string, bool) {
	if !strings.HasPrefix(content, "---\n") {
		return "", false
	}

	lines := strings.Split(content, "\n")
	for _, line := range lines[1:] {
		if line == "---" {
			return "", false
		}
		title, ok := strings.CutPrefix(line, "title: ")
		if ok {
			return strings.TrimSpace(title), true
		}
	}
	return "", false
}

func firstMarkdownHeading(content string) (string, bool) {
	for _, line := range strings.Split(content, "\n") {
		heading, ok := strings.CutPrefix(line, "# ")
		if ok {
			return strings.TrimSpace(heading), true
		}
	}
	return "", false
}
