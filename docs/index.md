---
title: a3
layout: home
---

<section class="hero" aria-labelledby="hero-title">
  <img class="hero-logo" src="{{ '/assets/a3-logo-transparent.png' | relative_url }}" alt="a3 Signal Echo logo" width="400" height="282">
  <h1 id="hero-title">One Go API for CLI-backed agents.</h1>
  <p class="hero-copy">a3 runs local agent CLIs as managed subprocesses, including Grafana Assistant through gcx; for direct cloud model APIs, use <a href="https://github.com/grafana/ai-sdk">grafana/ai-sdk</a>.</p>
  <div class="hero-actions">
    <a class="button button-primary" href="#start">Get started</a>
    <a class="button" href="{{ '/go/' | relative_url }}">Go API reference</a>
    <a class="button" href="https://github.com/grafana/a3">GitHub</a>
  </div>
</section>

<section class="providers" aria-labelledby="providers-title">
  <h2 id="providers-title">Supported agents</h2>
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
    <h2 id="start-title">Ask an agent</h2>
  </div>
{% highlight shell %}go get github.com/grafana/a3{% endhighlight %}
{% highlight go %}client := a3.New()
defer client.Close()

result, err := client.Ask(ctx, a3.Request{
    Provider: a3.Codex,
    Prompt:   "Summarize this repository.",
})
if err != nil {
    return err
}
fmt.Println(result.Message){% endhighlight %}
</section>

<section class="docs-section" aria-labelledby="stream-title">
  <div class="section-heading">
    <h2 id="stream-title">Stream a conversation</h2>
  </div>
{% highlight go %}conversation, err := client.Start(ctx, a3.Request{
    Provider: a3.Claude,
    Prompt:   "Review the open changes.",
})
if err != nil {
    return err
}

for event := range conversation.Stream(ctx) {
    switch event := event.(type) {
    case a3.TextEvent:
        fmt.Print(event.Delta)
    case a3.InteractionEvent:
        if event.Status != a3.StatusRunning {
            continue
        }
        response, err := promptUser(event)
        if err != nil {
            return err
        }
        if err := conversation.InteractionReply(ctx, event.ID, response); err != nil {
            return err
        }
    }
}

result, err := conversation.Wait(ctx)
if err != nil {
    return err
}
fmt.Println(result.Message){% endhighlight %}
  <p>Call <code>Stream</code> before <code>Wait</code> when the stream owns interactions. A running <code>InteractionEvent</code> accepts one valid response containing offered choice IDs, allowed text, or a cancellation through <code>InteractionReply</code>. Invalid replies can be corrected and retried; unknown, completed, invalid, and provider-transport failures have distinct errors.</p>
  <p>If no handler is selected and no public stream is requested, <code>Wait</code> safely cancels pending interactions before waiting. It never approves a request automatically.</p>
  <p class="section-note">Need follow-ups, continuation, hooks, exact commands, or provider details? Browse the <a href="{{ '/go/' | relative_url }}">complete Go API reference</a> and <a href="{{ '/providers.html#interaction-compatibility' | relative_url }}">interaction compatibility table</a>.</p>
</section>

<section class="docs-section" aria-labelledby="interaction-title">
  <div class="section-heading">
    <h2 id="interaction-title">Apply an interaction policy</h2>
  </div>
  <p>Services that do not want UI-owned prompts can install one default handler on the client. A non-nil <code>Request.InteractionHandler</code> replaces that default for a single conversation.</p>
{% highlight go %}client := a3.New(a3.WithInteractionHandler(
    func(ctx context.Context, event a3.InteractionEvent) (a3.InteractionResponse, error) {
        return policy.Decide(ctx, event)
    },
))
defer client.Close(){% endhighlight %}
  <p>While a handler is deciding, a3 keeps reading the provider protocol but pauses ordered public delivery. It then emits one terminal interaction snapshot and resumes buffered delivery. Handler errors fail closed with a provider-safe cancellation or denial. Secret responses are delivered to the provider but never copied into streams, replay, hooks, logs, or returned errors.</p>
</section>

<section class="uses" aria-labelledby="uses-title">
  <h2 id="uses-title">Use a3 to</h2>
  <div class="use-grid">
    <article><h3>Switch agents</h3><p>Keep one request and lifecycle model across supported CLIs.</p></article>
    <article><h3>Build interfaces</h3><p>Stream text, activity, and provider prompts into terminals, web apps, or review tools.</p></article>
    <article><h3>Automate work</h3><p>Run agent tasks from Go services and GitHub workflows.</p></article>
  </div>
</section>

<section class="docs-section" aria-labelledby="observability-title">
  <div class="section-heading">
    <p class="eyebrow">Optional instrumentation</p>
    <h2 id="observability-title">Record Agent Observability telemetry</h2>
  </div>
  <p>The separate <code>github.com/grafana/a3/instrumentation/agento11y</code> module adapts an application-owned Grafana Agent Observability SDK client into an a3 lifecycle hook. Keeping it optional means the root a3 module does not depend on the SDK or OpenTelemetry.</p>
  <pre><code>telemetry := sdk.NewClient(sdk.Config{
    AgentName: "reviewer",
    Tags:      map[string]string{"service": "reviewer"},
})
defer telemetry.Shutdown(context.Background())

hook, err := agento11y.New(telemetry)
if err != nil {
    return err
}
client := a3.New(a3.WithHook(hook))</code></pre>
  <p>The <code>a3</code> CLI is also a separate module and can opt in without changing the root library dependency graph. Set <code>AGENTO11Y_ENDPOINT</code> or pass <code>--o11y-endpoint</code>; endpoint presence enables telemetry. Transport, auth mode, tenant ID, and static tags can come from their canonical <code>AGENTO11Y_*</code> environment variables or matching non-secret CLI flags. Keep <code>AGENTO11Y_AUTH_TOKEN</code> in the environment or a secret store rather than exposing it in process arguments.</p>
  <p><a href="{{ '/go/instrumentation-agento11y.html' | relative_url }}">Read the adapter API reference</a>.</p>
</section>

<section class="final-cta" aria-label="Documentation links">
  <h2>Ready to build?</h2>
  <p><a href="{{ '/go/' | relative_url }}">Read the Go API reference</a> or <a href="https://github.com/grafana/a3">view the source on GitHub</a>.</p>
</section>
