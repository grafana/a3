---
title: A3
layout: home
---

<section class="hero" aria-labelledby="hero-title">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="{{ '/assets/a3-logo-dark.png' | relative_url }}">
    <source media="(prefers-color-scheme: light)" srcset="{{ '/assets/a3-logo-light.png' | relative_url }}">
    <img class="hero-logo" src="{{ '/assets/a3-logo.png' | relative_url }}" alt="A3 Signal Echo logo" width="400" height="210">
  </picture>
  <h1 id="hero-title">One Go API for coding agents.</h1>
  <p class="hero-copy">A3 runs local coding-agent CLIs as managed subprocesses; for direct cloud model APIs, use <a href="https://github.com/grafana/ai-sdk">grafana/ai-sdk</a>.</p>
  <div class="hero-actions">
    <a class="button button-primary" href="#start">Get started</a>
    <a class="button" href="{{ '/go/' | relative_url }}">Go API reference</a>
    <a class="button" href="https://github.com/grafana/a3">GitHub</a>
  </div>
</section>

<section class="providers" aria-labelledby="providers-title">
  <h2 id="providers-title">Works with the agents you already use</h2>
  <div class="provider-strip">
    <a href="https://github.com/anthropics/claude-code" title="Claude Code"><img src="{{ '/assets/providers/claude-code.png' | relative_url }}" alt="Claude Code"></a>
    <a href="https://github.com/openai/codex" title="Codex"><img src="{{ '/assets/providers/codex.png' | relative_url }}" alt="Codex"></a>
    <a href="https://github.com/google-gemini/gemini-cli" title="Gemini CLI"><img src="{{ '/assets/providers/gemini-cli.png' | relative_url }}" alt="Gemini CLI"></a>
    <a href="https://github.com/cursor/cursor" title="Cursor"><img src="{{ '/assets/providers/cursor.png' | relative_url }}" alt="Cursor"></a>
    <a href="https://github.com/QwenLM/qwen-code" title="Qwen Code"><img src="{{ '/assets/providers/qwen-code.png' | relative_url }}" alt="Qwen Code"></a>
    <a href="https://github.com/anomalyco/opencode" title="opencode"><img src="{{ '/assets/providers/opencode.png' | relative_url }}" alt="opencode"></a>
    <a href="https://github.com/earendil-works/pi" title="Pi Coding Agent"><img src="{{ '/assets/providers/pi.svg' | relative_url }}" alt="Pi Coding Agent"></a>
  </div>
</section>

<section id="start" class="docs-section" aria-labelledby="start-title">
  <div class="section-heading">
    <p class="eyebrow">Start small</p>
    <h2 id="start-title">Ask an agent</h2>
  </div>
  <pre><code>go get github.com/grafana/a3</code></pre>
  <pre><code>client := a3.New()
defer client.Close()

result, err := client.Ask(ctx, a3.Request{
    Provider: a3.Codex,
    Prompt:   "Summarize this repository.",
})
if err != nil {
    return err
}
fmt.Println(result.Message)</code></pre>
</section>

<section class="docs-section" aria-labelledby="stream-title">
  <div class="section-heading">
    <p class="eyebrow">Go live</p>
    <h2 id="stream-title">Stream a conversation</h2>
  </div>
  <pre><code>conversation, err := client.Start(ctx, a3.Request{
    Provider: a3.Claude,
    Prompt:   "Review the open changes.",
})
if err != nil {
    return err
}

for event := range conversation.Stream(ctx) {
    if text, ok := event.(a3.TextEvent); ok {
        fmt.Print(text.Delta)
    }
}

result, err := conversation.Wait(ctx)
if err != nil {
    return err
}
fmt.Println(result.Message)</code></pre>
  <p class="section-note">Need follow-ups, continuation, hooks, or exact commands? Browse the <a href="{{ '/go/' | relative_url }}">complete Go API reference</a>.</p>
</section>

<section class="uses" aria-labelledby="uses-title">
  <p class="eyebrow">Built for orchestration</p>
  <h2 id="uses-title">Use A3 to</h2>
  <div class="use-grid">
    <article><h3>Switch agents</h3><p>Keep one request and lifecycle model across supported CLIs.</p></article>
    <article><h3>Build interfaces</h3><p>Stream text and activity into terminals, web apps, or review tools.</p></article>
    <article><h3>Automate work</h3><p>Run agent tasks from Go services and GitHub workflows.</p></article>
  </div>
</section>

<section class="final-cta" aria-label="Documentation links">
  <h2>Ready to build?</h2>
  <p><a href="{{ '/go/' | relative_url }}">Read the Go API reference</a> or <a href="https://github.com/grafana/a3">view the source on GitHub</a>.</p>
</section>
