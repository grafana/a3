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
