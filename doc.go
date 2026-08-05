// Package a3 runs CLI coding agents — Claude, Codex, Gemini, Cursor, Qwen, opencode,
// and Pi — behind one small, uniform Go API.
//
// To access cloud model APIs, you may be looking for https://github.com/grafana/ai-sdk.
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
// [DiscoverProviders] is intentionally a cheap executable lookup. Use
// [InspectSkills] when a caller needs a fresh, version-specific structured
// probe of an installed provider's effective skill catalog, process-local
// policy enforcement, and native activity support. Unsupported catalogs are a
// successful inspection result rather than an error.
//
// Request.Skills constrains the native skill registry for provider processes
// managed by Client.Start or Client.Ask and their child work. Client.StartCommand
// ignores it because its CommandSpec is caller-owned. Exact enforcement is not
// a filesystem sandbox: ordinary file and shell tools may still read a SKILL.md
// file. Model-only enforcement requires an explicit
// SkillPolicy.AllowModelOnly opt-in. a3 applies policies without modifying
// persistent user, project, or provider configuration.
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
// a3 can continue a conversation that was started directly with a provider.
// [Continuation] is intentionally the selected provider's opaque native
// session or thread ID, not an a3-only token. Set Request.Provider to the
// provider that created the ID; a3 passes it through that provider's native
// resume mechanism:
//
//	nativeThreadID := "thread-started-outside-a3"
//	conversation, err := client.Start(ctx, a3.Request{
//		Provider:     a3.Codex,
//		Continuation: a3.Continuation(nativeThreadID),
//		Prompt:       "Continue by reviewing the uncommitted changes.",
//	})
//	if err != nil {
//		return err
//	}
//	result, err := conversation.Wait(ctx)
//	if err != nil {
//		return err
//	}
//	fmt.Println(result.Message)
//
// Because the continuation is known at startup, the conversation emits a
// replayable [ContinuationEvent] promptly. Result.Continuation retains the
// provider's latest/final native ID after completion.
//
// Advanced use starts a live conversation. Stream returns lifecycle, child
// thread, text, and activity events in order, allowing a UI to render a response
// as it arrives. Use [Conversation.IsRootThread] to distinguish root output
// from child-thread output. Providers that expose child identity emit
// ThreadEvent snapshots and attribute their ordinary text and activity events
// with the matching ThreadID. ThreadID is local to streamed child work; it is
// not a Continuation and cannot resume a session.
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
//		case a3.ContinuationEvent:
//			// Persist event.Continuation for early recovery or resumption.
//		case a3.ThreadEvent:
//			// Update the child thread identified by event.ID.
//		case a3.TextEvent:
//			if conversation.IsRootThread(event.ThreadID) {
//				// Render root-conversation text.
//			}
//			fmt.Print(event.Delta)
//		case a3.ActivityEvent:
//			if !conversation.IsRootThread(event.ThreadID) {
//				// Attribute activity to the child identified by event.ThreadID.
//			}
//		}
//	}
//	// Wait returns the final summary after the stream has closed.
//	result, err := conversation.Wait(ctx)
//	if err != nil {
//		return err
//	}
//	fmt.Println(result.Message)
//
// See the project documentation for a concise walkthrough, or the generated
// package reference for every exported type and method.
package a3
