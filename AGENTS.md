<!-- hatch:begin v1 -->
# 001 Development Workflow

Always use TDD. Start implementation work by writing or updating the failing
test that describes the intended behavior, then make the smallest change needed
to pass it, and keep the relevant test suite passing as the work evolves.

Documentation and README content changes are exempt from TDD. Do not add or
update tests merely to assert prose, headings, links, examples, or other content
in documentation or README files. Review those changes directly and use
rendering, formatting, or link checks when they are useful.

Isolate project work on its own git branch, and reach for a git worktree when it
keeps parallel work apart. When you share one local checkout across several
tasks, create a task-specific worktree outside the repository so feature, fix,
and documentation branches stay isolated from the main checkout and from other
in-progress branches. When you already have a dedicated or throwaway checkout for
a single task, such as a CI job that owns the whole workspace, just work in it on
a task branch instead of adding a worktree.

Never create a git worktree nested inside the repository, for example under a
tooling directory like `.claude/`. Git records the nested checkout as a gitlink
rather than your real edits, which silently produces broken commits and pull
requests.

# 002 Conventional Commits

Use Conventional Commits for all commit messages.

Format commit subjects as `<type>(<scope>): <description>` when a scope is
helpful, or `<type>: <description>` when it is not. Use lowercase types such as
`feat`, `fix`, `docs`, `test`, `refactor`, `chore`, `build`, or `ci`.

Keep the subject imperative, concise, and focused on the user-visible or
developer-visible change. Add a body when the reasoning, tradeoffs, or migration
notes are not obvious from the subject.

# 003 Go Style

Write Go in the spirit of Mat Ryer's coding patterns: optimize for
line-of-sight readability so the happy path is easy to scan and error handling
is explicit.

Prefer small focused functions, table-driven tests for cases, tiny interfaces
defined near their consumers, clear errors with useful context, and concrete
types until an abstraction has proved it is needed.

Never ignore errors. If a function returns an error, handle it, return it with
context, or make the intentionally safe exception explicit in code structure
instead of discarding it with the blank identifier.

When in doubt, prefer to avoid needless abstraction, package-level cleverness,
and indirection that makes call flow harder to follow.

# 004 GitHub Issues

When creating GitHub issues for project work, do not add a discovery label by default.
Only add labels when the user asks for them or when they are useful as ordinary
triage metadata.

Do not open follow-up issues for work you notice in passing unless it is
very important. Prefer to record minor follow-ups in the pull request
description, and reserve new issues for significant problems, such as serious
bugs or blocking gaps, that clearly need their own tracking.

# 005 Issue and PR Attribution

Only add an agent attribution marker to GitHub issue and pull request titles or
comments when the agent identity is known and the marker truthfully identifies
the agent that produced the work. Never use `<a3:claude>` unless the work was
produced by Claude. If no trustworthy marker is available, omit attribution
instead of guessing.

When a marker is used in a title, keep it as the last element after any existing
prefix or scope. When a marker is used in an issue or pull request comment,
begin the
comment with the marker on its own line.

# 006 Pull Request Lifecycle

Open a draft pull request only while work is still in progress and the pull
request is not ready to merge.

When the requested work is complete, relevant checks pass, and you believe the
pull request is ready to merge, mark it ready for review. Do not leave completed,
merge-ready work in draft.
<!-- hatch:end v1 -->
