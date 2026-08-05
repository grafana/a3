<p align="left">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/a3-logo-dark.png">
    <source media="(prefers-color-scheme: light)" srcset="docs/assets/a3-logo-light.png">
    <img alt="A3 Signal Echo logo" src="docs/assets/a3-logo.png" width="160">
  </picture>
</p>

One Go API for local coding-agent CLIs. For direct cloud model APIs, use
[grafana/ai-sdk](https://github.com/grafana/ai-sdk).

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

- [Documentation](https://fuzzy-carnival-p3vw26j.pages.github.io/)
- [Go API reference](https://fuzzy-carnival-p3vw26j.pages.github.io/go/)
