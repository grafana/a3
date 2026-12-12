
//
// The Node side of the CursorSDK worker protocol. ../protocol.go is the Go
// side and documents the exchange; keep the two in step.
//
// JSON lines: a3 writes one request per line to stdin, the worker writes one
// message per line to stdout. Everything else the worker or the SDK prints
// goes to stderr, so stdout carries frames only.
//
// Requests (a3 → worker):
//   {type:"start", version, sdkDir, apiKey?, agentId?, cwd, model, mode,
//    sandbox?, localNetwork?, autoReview, settingSources, mcpServers?,
//    relayedServers?:[{name, url, headers?, tools}], message:{text, images?},
//    summarize?}
//   {type:"steer", id, text}
//   {type:"cancel"}
// Omitted sandbox delegates to the SDK; true/false are explicit overrides.
//   {type:"models", version, sdkDir, apiKey?}
//   {type:"login", version, sdkDir, apiKeyName, credentialFile}
//
// Messages (worker → a3):
//   {type:"agent", agentId}
//   {type:"run", runId}
//   {type:"update", update}            the SDK's InteractionUpdate, as sent
//   {type:"steered", id, outcome, error?}  outcome: delivered | followup | queued
//   {type:"contextUsage", usedTokens, maxTokens}
//   {type:"done", status, usage?, error?}  status: finished | cancelled | error;
//                                      usage: the SDK's TokenUsage, summed over
//                                      the turn's runs, when Cursor reported it
// Omitted sandbox delegates to the SDK; true/false are explicit overrides.
//   {type:"models", models?, error?}
//   {type:"loginUrl", url}             the sign-in page for the user to open
//   {type:"login", error?}             the sign-in ended; on success the
//                                      credential is in credentialFile, 0600
//
// The credential never goes to stdout: a3 keeps stdout as output.

export const PROTOCOL_VERSION = 3;

const writeStdout = process.stdout.write.bind(process.stdout);

/** Writes one message frame to stdout. */
export function send(message) {
  writeStdout(`${JSON.stringify(message, replacer)}\n`);
}

/**
 * Calls done once every frame written so far has left for a3. reserveStdout
 * sends process.stdout.write to stderr, so this waits on the real stdout:
 * a frame larger than the pipe buffer is still being written when the
 * worker would exit, and process.exit would cut it.
 */
export function flush(done) {
  writeStdout("", done);
}

/** Reads one request frame. Returns undefined for a line that is not one. */
export function decode(line) {
  if (line.trim() === "") return undefined;
  try {
    const request = JSON.parse(line);
    return typeof request === "object" && request !== null && typeof request.type === "string" ? request : undefined;
  } catch {
    return undefined;
  }
}

/** The error fields a3 shows: a message and the SDK's code, never a stack. */
export function errorFields(error) {
  if (error === undefined || error === null) return undefined;
  const message = typeof error.message === "string" && error.message !== "" ? error.message : String(error);
  const code = typeof error.code === "string" && error.code !== "" ? error.code : undefined;
  return code === undefined ? { message } : { message, code };
}

/** Sends every console line to stderr, so a log never breaks a frame. */
export function reserveStdout() {
  const toStderr = process.stderr.write.bind(process.stderr);
  process.stdout.write = toStderr;
  console.log = console.info = console.debug = console.warn = console.error;
}

function replacer(_key, value) {
  if (typeof value === "bigint") return value.toString();
  if (value instanceof Uint8Array) return Buffer.from(value).toString("base64");
  return value;
}
