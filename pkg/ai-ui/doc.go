// Package aiui connects A3's ordered provider-neutral conversation stream to the
// Vercel AI SDK UIMessage protocol. ServeChat starts and owns a conversation for
// one HTTP chat response; PipeStream projects application-captured Event,
// NamedData, Finish, and Abort chunks without taking conversation ownership.
// Conversation lifecycle snapshots are persistent data-conversation parts whose
// data includes operation capabilities and host-local process and process-group
// identifiers.
package aiui
