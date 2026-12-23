# Native goals

Request a native goal with `Request.Goal`. Observe its snapshots through
`GoalEvent` on `Stream` or `StreamDeltas`. A nil event goal means cleared or
absent. Each subscriber owns its snapshot and optional token budget.

```go
conversation, err := client.Start(ctx, a3.Request{
    Provider: a3.Codex,
    Goal: &a3.GoalAction{Kind: a3.GoalSet, Objective: "Fix the failing tests."},
})
if err != nil {
    return err
}
```

| Provider | Request actions | Live `ControlGoal` | State observation |
| --- | --- | --- | --- |
| Codex | Set, get, pause, resume, clear | All five actions while the thread is live | Native goal RPC responses and root thread notifications, including budgets and usage |
| Claude | Set, get, clear | Unsupported | Native synthetic `/goal` acknowledgements and Stop-hook evaluations; completion inferred from a successful final result after a model reply, with no reported background work |
| Antigravity | Set | Unsupported | Turn-scoped command lifetime: active before sending advertised `/goal`, then nil when the run settles; no persistence or completion claim |
| Other providers, exact commands | Unsupported | Unsupported | No native goal integration |

Runtime versions and feature flags can reject supported operations. Use
`errors.Is(err, a3.ErrNativeGoalsUnsupported)` for unsupported provider actions,
missing Codex goal methods or disabled goals, Claude's recognized unknown-command
reply, or an Antigravity session that does not advertise `/goal`. Other native
refusals and malformed RPC responses retain their errors. Unknown Codex goal
statuses are preserved, rather than treated as active.

`GoalSet` requires a nonempty UTF-8 objective of at most 4,000 characters.
Only set accepts an objective. Get, pause, resume and clear require a request
`Continuation`; get/pause/clear cannot carry prompt content or a subagent follow.
Claude and Antigravity generate their slash-command prompt, so do not also set
`Prompt`. Codex set/resume accept a caller prompt or use a small default prompt.
Codex goal actions cannot also compact or revert a thread. Images remain
caller-owned paths under the ordinary image-input contract.

On a running Codex conversation, the only goal control method is:

```go
goal, err := conversation.ControlGoal(ctx, a3.GoalAction{Kind: a3.GoalPause})
```

It waits for the native acknowledgement and returns an owned goal snapshot.
Cancellation stops waiting; it cannot retract a request already sent. Later
native replies or notifications may still report that mutation. Requests before
thread startup, after settlement or after process exit fail. Outstanding callers
are released on completion or process exit. A refused live control leaves the
normal turn running; a failed request-started goal operation fails that run.

Codex set establishes a paused goal, starts the requested turn, then activates
the goal after turn startup. Replacing a goal in an existing thread first clears
it. a3 observes Codex's own continuation turns: it does not create a separate
agent loop. After a successful turn with an active goal, it waits up to five
seconds for a native continuation. Without one it requests pause and waits up to
two seconds for acknowledgement; refusal or timeout fails the run. Stop makes a
bounded attempt to pause active or activating goals before process cleanup;
failed or unacknowledged mutations never create a synthetic paused snapshot.

`Ask`, `Wait`, interaction ownership and their cancellation rules are unchanged.
A Codex goal run can span multiple provider-started turns. A successful wait
means the run ended, not that the objective was achieved: inspect the last goal
status. Idle Codex get/pause/clear send no user turn. Claude's controls are native
slash-command turns and follow its normal input and result lifecycle.

For a resumed Claude session, `Request.InitialGoal` can carry the caller's last
observed goal. Claude's Stop-hook records identify the objective and feedback but
do not replay the earlier set acknowledgement. The optional seed lets the
tracker match those records and retain check counts. It is copied, never sent to
the provider, never emitted by itself, and never treated as authoritative
provider state. Omit it when state is unknown, or query with `GoalGet` first.
Other providers and fresh Claude sessions reject it. a3 does not store goal state
between conversations.
