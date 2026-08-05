// Package a3 runs CLI coding agents — Claude, Codex, Gemini, Cursor, Qwen, opencode,
// and Pi — behind one small, uniform Go API.
//
// At a high level you describe an invocation with a [Request] (which
// [Provider] to run and what prompt to send) and hand it to a [Client]. The
// client builds the right provider command, starts and tracks the conversation, and
// reports back. Use [Client.Ask] for one-shot
// prompts, [Client.Start] for a live [Conversation], and
// [Client.StartCommand] when the command must be supplied exactly.
// Pi uses its JSONL RPC mode for both one-shot and live conversations.
//
// The pieces fit together in layers:
//
//   - [Client] owns conversation startup, tracking, and cleanup.
//   - [Request] describes one agent invocation in a provider-independent way.
//   - [Conversation] is a single live invocation you can stream, write input to,
//     wait on, and stop.
//   - [Result] is the final outcome once a conversation has finished.
//
// Process launch instrumentation is deliberately separate from those
// lifecycle APIs. Set [Request.Instrumenter] to an implementation of
// github.com/grafana/a3/pkg/instrumentation.Instrumenter when a command should
// be wrapped or have environment added before launch.
//
// Basic use starts an agent, waits for its answer, and then closes the client.
// Ask owns the short-lived conversation for you, so it is the best default when
// one prompt and one final result are all the caller needs:
//
//	client := a3.New()
//	defer client.Close()
//
//	result, err := client.Ask(ctx, a3.Request{
//		Provider: a3.Codex,
//		Prompt:   "Summarize this repository.",
//	})
//	if err != nil {
//		return err
//	}
//	fmt.Println(result.Message)
//
// Advanced use starts a live conversation. Stream returns lifecycle, text, and
// activity events in order, allowing a UI to render a response as it arrives.
// Calling Input transfers input-closure responsibility to the caller, so close
// it after the final caller message. If Input is never called, Wait closes it
// automatically before waiting for the provider to finish:
//
//	conversation, err := client.Start(ctx, a3.Request{
//		Provider: a3.Claude,
//	})
//	if err != nil {
//		return err
//	}
//	input := conversation.Input()
//	if _, err := io.WriteString(input, "Review the open changes."); err != nil {
//		return err
//	}
//	if err := input.Close(); err != nil {
//		return err
//	}
//	for event := range conversation.Stream(ctx) {
//		switch event := event.(type) {
//		case a3.TextEvent:
//			fmt.Print(event.Delta)
//		case a3.ActivityEvent:
//			// Update an activity view.
//		}
//	}
//	// Wait returns the final summary after the stream has closed.
//	result, err := conversation.Wait(ctx)
//	if err != nil {
//		return err
//	}
//	fmt.Println(result.Message)
//
// See the package README for a concise walkthrough and links to the complete
// API, CLI, and GitHub Action guides.
package a3
