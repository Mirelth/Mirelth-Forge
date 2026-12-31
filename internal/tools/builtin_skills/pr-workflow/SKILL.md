---
name: pr-workflow
description: Prepare, review, and land a pull request: inspect the diff, run checks, write an evidence-based PR description, and keep commits atomic.
version: "1.0.0"
globs:
  - "**/*"
paths:
  - "."
allowed-tools:
  - read_file
  - edit_file
  - grep
  - glob
  - bash
  - repo_map
  - todo_write
---
# PR Workflow

Use when the user asks to prepare or update a pull request, commit changes cleanly, or verify a PR before review.

## Procedure
1. Check repository state and branch: `git status`, `git diff --stat`, and `git diff` against the base branch.
2. Ensure the diff contains only intended changes; remove debug prints, generated junk, and accidental secrets.
3. Split work into atomic commits that each build and pass focused tests.
4. Run the relevant tests and linters, recording exact commands and results; fix failures before opening the PR.
5. Write a PR description with: problem, change summary, verification evidence, risk/rollback notes, and follow-ups.
6. Link related issues or roadmap items when they exist; do not claim checks you did not run.
7. Report branch name, commit hashes, test output summary, and any remaining unchecked items.

## Verification
- Re-run `git status` after committing to confirm no unintended files remain.
- The PR description must match the final diff, not an earlier draft.
- Never force-push or rewrite shared history without explicit user approval.

## Output contract
- Branch, commit list, tests run and results, PR body, leftovers.

## Do not
- Do not commit secrets, local config, or unrelated dirty worktree changes.
- Do not merge or push to protected branches unless the user explicitly asks.
