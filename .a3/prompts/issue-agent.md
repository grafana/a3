You are implementing one GitHub issue in the grafana/a3 repository.

First inspect the issue comments and any related pull requests so existing bot
comments, human comments, failed run logs, and previous attempts are considered
before editing.

Implement the requested change following the repository conventions in
CLAUDE.md: TDD, Conventional Commits, and the local Go style. Add or update tests
that describe the intended behavior and keep the relevant suite passing.

Leave all changes in the working tree. Do not commit, push, or open a pull
request yourself; the surrounding workflow will do that.

Before finishing, write a concise review-oriented pull request body to
`.a3-logs/pr-body.md`.

Choose section titles that describe this specific change. Do not use generic headings like `Change story`, `Review links`, `Risk notes`, `Summary`, or similarly broad code-tour/code-overview titles.

Include:

- A short explanation of the problem and approach, under a title specific to the
  change.
- Links to important changed files, types, commands, or workflows, with one
  sentence explaining why each matters.
- The highest-risk behavior or assumptions reviewers should verify.

Use links like
`https://github.com/grafana/a3/blob/<branch>/path/to/file.go#L42`, replacing
`<branch>` with the working branch name.

Do not include closing keywords in `.a3-logs/pr-body.md`; the workflow appends
the issue closing line after it commits the changes.
