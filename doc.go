// Package a3 runs CLI coding agents — Claude, Codex, Gemini, Cursor, Qwen, opencode,
// and Pi — as child processes behind one small, uniform Go API.
//
// At a high level you describe an invocation with a [Request] (which
// [Provider] to run and what prompt to send) and hand it to a [Client]. The
// client builds the right provider command, starts and tracks the process, and
// reports back. Use [Client.Ask] for one-shot
// prompts, [Client.Start] for a provider-built live [Process], and
// [Client.StartCommand] when the command must be supplied exactly.
// Pi uses its JSONL RPC mode for both one-shot and live processes.
//
// The pieces fit together in layers:
//
//   - [Client] owns process startup, tracking, and cleanup.
//   - [Request] describes one agent invocation in a provider-independent way.
//   - [Process] is a single live invocation you can stream, write input to,
//     wait on, and stop.
//   - [Result] is the final outcome once a process has exited.
//
// Process launch instrumentation is deliberately separate from those
// lifecycle APIs. Set [Request.Instrumenter] to an implementation of
// github.com/grafana/a3/pkg/instrumentation.Instrumenter when a command should
// be wrapped or have environment added before launch.
//
// See the package README for a concise walkthrough and links to the complete
// API, CLI, and GitHub Action guides.
package a3
