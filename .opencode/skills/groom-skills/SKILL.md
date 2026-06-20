---
name: groom-skills
description: Review recent agent run logs and the existing skills and rules to spot guidance that would help agents work faster, and open PRs that add it or retire instructions that have gone stale.
metadata:
  generated: hatch@v1.2.0
  source: .hatch/_skills/groom-skills/SKILL.md
---

# groom-skills

Use this skill when asked to review how well the project's agent guidance is
working: to look at recent agent runs and decide whether new skills or rules
would help agents do their work faster, and whether existing skills or rules
have gone stale and should be cleaned up.

The goal is concrete, reviewable proposals — a small set of new or updated
hatch sources, and a PR for each coherent change.

## Where The Inputs Live

- Recent agent runs are recorded as JSONL stream logs under `.a3-logs/` in the
  target repo. Each line is one streamed event: assistant text, tool calls,
  tool results, and usage. The most recently modified files are the most
  relevant runs.
- The single source of truth for agent guidance is `.hatch/`. Skills live under
  `.hatch/_skills/<slug>/SKILL.md` and rules under `.hatch/_rules/<slug>.md`.
  The generated files under `.claude/`, `.agents/`, `.cursor/`, `.opencode/`,
  `CLAUDE.md`, `AGENTS.md`, and `.rules` are outputs, never edit them by hand.
  Use the `hatch` skill for the authoring and regeneration workflow.

## Read Recent Runs

1. List the most recently modified run logs:

   ```sh
   ls -t .a3-logs/*.log
   ```

2. Skim each recent run for friction signals rather than reading every line.
   Useful signals:

   - Repeated tool calls that rediscover the same facts across runs, for
     example the same `ls`, `grep`, or `gh` invocations every time.
   - Long detours before the agent finds the right file, command, or
     convention.
   - Failed commands that a documented rule would have prevented, such as the
     wrong test command, the wrong build step, or a missing flag.
   - Permission prompts or retries for commands the project clearly expects to
     be routine.
   - Questions the agent had to re-derive that a skill could answer once.

3. Group the friction by theme. A theme that shows up across several runs is a
   strong candidate for new guidance.

## Decide New Skills Or Rules

Turn recurring friction into the smallest guidance that removes it:

- Prefer a **rule** when the guidance is always-on and short: a convention, a
  command, or a constraint. Rules live in `.hatch/_rules/`.
- Prefer a **skill** when the guidance is a multi-step capability the agent
  invokes for a specific kind of task. Skills live in `.hatch/_skills/`.
- Do not add guidance for a one-off. Require the pattern to appear across more
  than one run, or to be expensive enough that a single occurrence justifies
  it.
- Keep each new skill or rule focused, and match the voice and structure of the
  existing `.hatch/` sources.

Author the change in `.hatch/`, then regenerate every target with `hatch gen`
following the `hatch` skill. Commit the `.hatch/` source and the regenerated
output together.

## Review Existing Skills For Staleness

Read the existing sources under `.hatch/_skills/` and `.hatch/_rules/` and check
them against the current repository:

- Commands, paths, file names, or flags that no longer exist or have changed.
- References to providers, labels, or workflows the project has dropped.
- Steps the recent runs show agents skipping or working around because they no
  longer match reality.
- Overlap or contradiction between two skills or rules.

Use `git log` and recent merged PRs to confirm that a referenced thing actually
changed before proposing an edit.

## Propose PRs

- Open a focused PR per coherent addition or cleanup rather than one large mixed
  PR. A new skill, a stale-reference fix, and a new rule are usually separate
  PRs.
- In the PR body, cite the run evidence: which runs showed the friction or the
  stale reference, and what the new or updated guidance changes.
- Edit only `.hatch/` sources plus the regenerated output, and never hand-edit a
  generated file.
- Follow the repository conventions: write tests first when code is involved,
  use Conventional Commits, and include a clear code tour in the PR body.
