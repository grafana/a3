// Package a3 runs CLI coding agents — Claude, Codex, Gemini, Qwen, opencode,
// and Pi — as child processes behind one small, uniform Go API.
//
// At a high level you describe an invocation with a [Request] (which
// [Provider] to run and what prompt to send) and hand it to a [Client]. The
// client builds the right provider command, launches the process, tracks it,
// enforces a concurrency limit, and reports back. Use [Client.Ask] for one-shot
// prompts, [Client.Start] for a provider-built live [Process],
// [Client.StartCommand] when the command and its stdio must be supplied exactly,
// and [NewPool] to run batches of independent requests with bounded concurrency.
// Pi uses its JSONL RPC mode for both one-shot and live processes.
//
// The pieces fit together in layers:
//
//   - [Client] owns process tracking, the concurrency limit, and cleanup.
//   - [Request] describes one agent invocation in a provider-independent way.
//   - [Process] is a single live invocation you can stream, write input to,
//     wait on, and stop.
//   - [Result] is the final outcome once a process has exited.
//   - [Pool] queues many independent requests for the client to run.
//
// See the package README for a layered walkthrough, runnable examples, and the
// full list of types and options.
package a3
