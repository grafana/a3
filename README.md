<p align="left"><img alt="a3 Signal Echo logo" src="docs/assets/a3-logo-transparent.png" width="160"></p>

a3 (Agent Abstraction API) is a Go API for local coding-agent CLIs.
For direct cloud model APIs, use [grafana/ai-sdk](https://github.com/grafana/ai-sdk).

<p align="left">
  <a href="https://github.com/anthropics/claude-code" title="Claude Code"><img src="docs/assets/providers/claude-code.png" alt="Claude Code" width="40" height="40"></a>
  <a href="https://github.com/openai/codex" title="Codex"><img src="docs/assets/providers/codex.png" alt="Codex" width="40" height="40"></a>
  <a href="https://github.com/google-gemini/gemini-cli" title="Gemini CLI"><img src="docs/assets/providers/gemini-cli.png" alt="Gemini CLI" width="40" height="40"></a>
  <a href="https://github.com/cursor/cursor" title="Cursor"><img src="docs/assets/providers/cursor.png" alt="Cursor" width="40" height="40"></a>
  <a href="https://github.com/QwenLM/qwen-code" title="Qwen Code"><img src="docs/assets/providers/qwen-code.png" alt="Qwen Code" width="40" height="40"></a>
  <a href="https://github.com/anomalyco/opencode" title="OpenCode"><img src="docs/assets/providers/opencode.png" alt="OpenCode" width="40" height="40"></a>
  <a href="https://github.com/earendil-works/pi" title="Pi Coding Agent"><img src="docs/assets/providers/pi.svg" alt="Pi Coding Agent" width="40" height="40"></a>
</p>

```sh
go get github.com/grafana/a3
```

```go
client := a3.New()
defer client.Close()

result, err := client.Ask(ctx, a3.Request{
	Provider: a3.Codex,
	Prompt:   "Summarize this repository.",
})
if err != nil {
	return err
}
fmt.Println(result.Message)
```

## Skills

`InspectSkills` performs a fresh, structured probe of one installed provider;
unlike `DiscoverProviders`, it may launch a short-lived read-only protocol
process and return an effective skill catalog:

```go
inspection, err := a3.InspectSkills(ctx, a3.SkillInspectionRequest{
	Provider: a3.Pi,
	Workdir:  repoDir,
})
if err != nil {
	return err
}
fmt.Println(inspection.Support.Catalog, inspection.Skills)
```

Use `Request.Skills` with `Client.Start` or `Client.Ask` for a process-local
conversation policy. `Client.StartCommand` ignores it because the caller owns
the exact command. Exact policies remove excluded skills from the provider's
native registry for the process and its child work, but they are not a
filesystem sandbox. Providers that can only hide or deny skills to the model
require the explicit `AllowModelOnly` opt-in. a3 never persists these policies
to user, project, or provider configuration.

```go
result, err := client.Ask(ctx, a3.Request{
	Provider: a3.Pi,
	Prompt:   "Review these changes.",
	Skills: a3.SkillPolicy{
		Mode:   a3.SkillModeOnly,
		Skills: []a3.SkillRef{{Name: "review"}},
	},
})
```

The CLI exposes the same inspection and policy surface:

```sh
a3 skills --provider pi --workdir . --json
a3 ask --provider pi --skills only --skill review "Review these changes."
```

See [provider skill compatibility](docs/providers.md#skill-compatibility) for
enforcement levels and version-specific limitations.

Provider-neutral conversations · Structured skill inspection and policy · Streamed events · [Child threads](docs/providers.md#child-thread-compatibility) · [Continuation](docs/providers.md#continuation-compatibility) · Lifecycle hooks · Exact-command execution · Capability-aware follow-ups · Agent interruption

- [Documentation](https://fuzzy-carnival-p3vw26j.pages.github.io/)
- [Go API reference](https://fuzzy-carnival-p3vw26j.pages.github.io/go/)
