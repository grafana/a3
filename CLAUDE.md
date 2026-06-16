<!-- hatch:begin v1 -->
# 001 Development Workflow

Always use TDD. Start implementation work by writing or updating the failing
test that describes the intended behavior, then make the smallest change needed
to pass it, and keep the relevant test suite passing as the work evolves.

Always use a git worktree for project work. Create task-specific worktrees for
feature, fix, or documentation changes so parallel agent work stays isolated
from the main checkout and from other in-progress branches.

# 002 Conventional Commits

Use Conventional Commits for all commit messages.

Format commit subjects as `<type>(<scope>): <description>` when a scope is
helpful, or `<type>: <description>` when it is not. Use lowercase types such as
`feat`, `fix`, `docs`, `test`, `refactor`, `chore`, `build`, or `ci`.

Keep the subject imperative, concise, and focused on the user-visible or
developer-visible change. Add a body when the reasoning, tradeoffs, or migration
notes are not obvious from the subject.
<!-- hatch:end v1 -->
