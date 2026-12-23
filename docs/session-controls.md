---
title: Session controls
layout: page
---

Use the root `a3.Client` and `a3.Request` for every provider. Native configuration
belongs in `pkg/claude`, `pkg/codex`, `pkg/cursorsdk`, `pkg/opencode` and `pkg/pi`.
Unsupported operations return errors; provider capabilities remain explicit.

## Questions and attachments

`InteractionEvent.Questions` describes structured questions. Reply with
`InteractionResponse.Answers`, keyed by question ID, using selected option labels
or free text. `ValidateQuestionAnswers` validates a response. Existing single
selection and text replies still work. Codex retains individual question delivery
by default; `Request.GroupQuestions` opts into grouped questions. Secret answers
are excluded from streams and replay. Permission prompts can carry a plan and
accept denial feedback independently of question answers. Claude shell approvals
also carry the complete command in `InteractionEvent.Command`, independent of
the tool's display name. Hosts must show it in full before allowing execution.

`Request.Images` accepts absolute paths and image media types for Claude, Codex,
Cursor SDK, Pi and ACP providers. `Request.Attachments` carries other files for
ACP agents, including audio, video, PDF and text. Native content is included only
when the agent advertises support and the payload fits the transport budget.
Unsupported, unreadable, oversized and explicit `PathOnly` attachments are sent
as file references instead. The agent still needs filesystem access to read them.

## Sessions and background work

Pass `Result.Continuation` to resume a session. `DescribeSession` lists supported
models, modes and thought levels. Treat returned choice IDs as opaque values.
`SignIn` and `SignOut` expose supported provider authentication flows; callers
own storage of any returned credential.

These three operations accept the existing `Request`, but ignore `Prompt`,
`Continuation`, `Images`, `Attachments`, `GroupQuestions` and `FollowSubagents`.
They also ignore `Claude.SkillCommand` and turn actions: `OpenCode.RewindAfterMessage`,
`CursorSDK.Summarize`, Codex's `ForkOnBusy`, `Compact`, `CollaborationMode` and
`RevertBeforeTurn`, and all Pi turn options. Ignored image and attachment paths
are never opened. The caller's request is unchanged.

Authentication also ignores `Model`, `SessionMode` and `ThoughtLevel`. ACP
discovery retains these choices because it opens a session; Cursor SDK discovery
ignores them because it lists account models without opening a session.

Each call with supplied ignored fields emits one warning containing the operation
and sorted field names, never values, paths or content. Configure a client with
`a3.WithWarningHandler(func(operation string, fields []string) { ... })` to handle
it. The default and a nil handler use standard `slog.Warn`; an explicit no-op
function suppresses warnings. Handlers run synchronously and must support
concurrent calls when the client is used concurrently. Calls without ignored
fields emit no warning.

Launch settings (`Provider`, `CommandPath`, `Workdir`, `ExtraArgs`, `Env`),
remaining provider configuration, permissions, MCP servers and workspace roots
retain their existing validation. This deliberately preserves checks for
provider mismatches, malformed security settings, managed argument conflicts and
invalid workspace paths, even during authentication. Metadata, interaction
handlers, event retention and output controls are also retained. Unsupported
providers, missing sign-in methods and unsupported logout still return errors.

Pi options support native model/thinking changes, compaction, forks before an
entry, extension navigation and entry reads. Entry reads emit `SessionTreeEvent`;
compaction and extension UI requests emit typed events. Codex supports native
compaction, rewind, collaboration mode, skills and configuration overrides.
A busy Codex session returns `ErrSessionBusy` and emits `SessionBusyEvent`;
`Codex.ForkOnBusy` explicitly opts into a fork. OpenCode can fork after a selected
message, and Cursor SDK can summarize a resumed conversation.

Child threads and background work remain visible through `ThreadEvent` and
`ActivityEvent`, with typed task steps, command exit codes and file diffs when
reported. `StopThread` stops a native child task where supported. OpenCode and
Antigravity child activity is followed internally. Stopping a conversation cleans
up owned processes; normal completion can leave intentional background work alive
until `Client.Close`. Close also ends descendants left by completed conversations
and leaves unrelated processes alone. Concurrent and repeated Close calls wait
for and return the same cleanup result, including any cleanup error.

Linux discovers inherited ownership marks. macOS can only prove ownership when
the process environment is readable. Processes with hidden, unreadable or malformed
same-user environments are skipped, since their ownership cannot be established.
Cleanup never kills an unproven process. Stop also uses descendant identities
recorded before stopping the CLI, but a hidden detached child after a normal
exit may remain alive. This platform limitation does not make unrelated
conversations fail.

After a CLI exits, capture allows up to 250 milliseconds of additional pipe-read
waiting before finishing the conversation. Time spent delivering captured lines
to stdout handlers or provider parsers does not consume this budget, so a busy
handler does not discard already buffered final output. If descendants still hold stdout/stderr open, the
client keeps draining those pipes and discards late output without changing the
completed result. This keeps writing background servers alive without retaining
an unbounded output buffer. Drain resources are released at EOF or explicitly
closed and awaited during Client.Close, after owned process cleanup.

Windows assigns each root to
a Job Object before it runs and retains nonempty jobs after normal root exit,
so detached descendants remain available for later Close even if they remove the
environment mark. Breakaway from the owner Job is not permitted; failure to
establish ownership fails launch. `LeftProcesses` on Windows lists a3 Job members,
but their command arguments are unavailable. Low-level Windows `Descendants`
inspection is limited to launchers in this process's retained a3 Job registry;
unmanaged roots return an error matching `errors.ErrUnsupported`.

On other platforms, ownership inspection and cleanup return errors matching
`errors.ErrUnsupported`; Close reports that limit rather than claiming successful
descendant cleanup. Process inspection and termination failures are returned,
not treated as an empty process inventory.

## Cursor SDK sandbox selection

`pkg/cursorsdk.Sandbox` is a provider-specific tri-state option on the existing
flat `Request.CursorSDK` field; no constructor is required:

```go
request := a3.Request{
    Provider: a3.CursorSDK,
    CursorSDK: cursorsdk.Options{Sandbox: cursorsdk.SandboxEnabled},
}
```

| Go value | CLI `--cursor-sdk-sandbox` | SDK override |
| --- | --- | --- |
| Omitted or `cursorsdk.SandboxDefault` (the zero value) | Omitted or `default` | `local.sandboxOptions` omitted |
| `cursorsdk.SandboxEnabled` | `on` | `enabled: true` |
| `cursorsdk.SandboxDisabled` | `off` | `enabled: false` |

For example: `a3 ask --provider cursor-sdk --cursor-sdk-sandbox on "Inspect this repository"`.
Existing Go callers using `Sandbox: true` or `false` must choose the named
Enabled or Disabled value; leaving it unset now delegates to the provider.
`LocalNetwork` and `AutoReview` require explicit `SandboxEnabled`; they never
silently enable sandboxing for a default request. Existing helper/platform and
user sandbox-file handling for LocalNetwork remains in place.

Default means the caller's installed SDK and configuration decide, not a promise
of sandboxing. a3 loads the caller-selected SDK directory and does not pin or
install an SDK version. Published source for `@cursor/sdk` 1.5.2 and 1.5.7 shows
that omission can preserve a configured per-user sandbox policy; without an
applicable policy the runtime selects `insecure_none`. Explicit Disabled bypasses
that policy. Use explicit Enabled when sandboxing is required. These are source
inspection results for those versions, not an authenticated live-provider test.

## MCP Apps

`Request.MCPServers` configures additional servers where supported. Activities
carry MCP call arguments, results and view metadata. While the conversation is
running, `MCPToolResource`, `ReadMCPResource` and `CallMCPTool` support an MCP Apps
host through Claude or Codex. Resource requests use `MCPResourceRequest`; optional
`OriginCallID` associates a read with its tool call. Results are bounded, and calls
end when their context or the provider process ends.

## Stream retention

Streams retain full replay by default. `Request.EventHistoryLimit` bounds the
number of retained events. A subscriber that falls behind receives
`ReplayGapEvent` before the retained events; each subscriber has its own cursor.
This bounds event history, while the accumulated final reply remains available
in `Result.Message`. `StreamDeltas` avoids repeated cumulative text copies.
`DiscardOutput` and `OnStdoutLine` control raw stdout capture separately; stderr
keeps its trailing 256 KiB in `Result.Stderr`. `Result.StderrTruncated` is true
once tail retention omits any captured bytes, and false for empty or complete
capture, including exactly 256 KiB. A protocol error can append a diagnostic
after the retained tail. These options do not impose a total process memory limit.

The AI UI adapter projects the additional events as named data parts, preserves
question/task metadata, and starts a new text part after mid-turn commentary.
The CLI supports individual questions interactively and grouped answers as JSON
keyed by question ID; `/cancel` cancels a prompt.

## Claude skill commands

Set `Request.Claude.SkillCommand` to a user-selected command such as
`/review the diff`. It becomes a separate final text block in the initial user
message, after the prompt and any images. Claude requires the command to start
a text block. Follow-up and steering messages do not repeat it. The caller owns
skill selection and must not derive commands from untrusted context.

## Single-consumer streams and inactivity

`Request.SingleConsumerStream` discards events only after delivery to a sole
`StreamDeltas` subscriber. Compaction pauses while several subscribers are
active. Leave `EventHistoryLimit` at zero to keep undelivered events; late
subscribers receive a replay gap for history already consumed. A canceled
subscriber does not discard its undelivered event. Full cumulative text is
released when the sole delta subscriber drains the closed stream.

An open Antigravity prompt fails after 15 minutes without progress. Agent and
subagent updates reset the watchdog. Pending permission and question prompts
pause it so time spent waiting for the user does not fail the turn. Other ACP
providers keep their existing behavior.
