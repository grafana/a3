// Package aiui connects A3's ordered provider-neutral process stream to the
// Vercel AI SDK UIMessage protocol. ServeChat enqueues and owns a process for
// one HTTP chat response; PipeStream projects application-captured Event,
// NamedData, Finish, and Abort chunks without taking process ownership. Process
// lifecycle snapshots are persistent data-process parts whose data includes
// operation capabilities and host-local process and process-group identifiers.
package aiui
