// Package aiui connects a3's ordered provider-neutral conversation stream to the
// Vercel AI SDK UIMessage protocol. ServeChat starts and owns a conversation for
// one HTTP chat response; PipeStream projects application-captured Event,
// NamedData, Finish, and Abort chunks without taking conversation ownership.
// Conversation lifecycle snapshots are persistent data-conversation parts whose
// data includes operation capabilities and host-local process and process-group
// identifiers. Provider prompts are persistent data-interaction parts; a
// Handler's separately mounted InteractionReplies endpoint routes authenticated,
// application-authorized responses back to its live conversations.
package aiui
