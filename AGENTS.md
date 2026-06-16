<!-- hatch:begin v1 -->
# 001 Development Workflow

Always use TDD. Start implementation work by writing or updating the failing
test that describes the intended behavior, then make the smallest change needed
to pass it, and keep the relevant test suite passing as the work evolves.

Always use a git worktree for project work. Create task-specific worktrees for
feature, fix, or documentation changes so parallel agent work stays isolated
from the main checkout and from other in-progress branches.
<!-- hatch:end v1 -->
