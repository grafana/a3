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
accept denial feedback independently of question answers.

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
up owned processes; normal completion can leave intentional background work alive.
Windows uses job objects for process ownership.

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
keeps a bounded tail. These options do not impose a total process memory limit.

The AI UI adapter projects the additional events as named data parts, preserves
question/task metadata, and starts a new text part after mid-turn commentary.
The CLI supports individual questions interactively and grouped answers as JSON
keyed by question ID; `/cancel` cancels a prompt.
