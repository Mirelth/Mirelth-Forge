---
name: root-cause-bisect
description: Find the root cause of a regression or failing/flaky test using reproduction, git bisect, minimal hypotheses, and evidence before fixing.
version: "1.0.0"
globs:
  - "**/*_test.go"
  - "**/*_test.*"
  - "**/*.go"
  - "**/*.ts"
  - "**/*.py"
paths:
  - "internal/"
  - "src/"
  - "tests/"
allowed-tools:
  - read_file
  - grep
  - glob
  - bash
  - repo_map
  - diagnostics
  - lsp_definition
  - lsp_references
  - task_output
  - todo_write
---
# Root Cause Bisect

Use when asked to debug a regression, bisect a failure, investigate a flaky test, or find why behavior broke between revisions.

## Procedure
1. Reproduce reliably and capture the exact failing command, environment, and full error output.
2. Shrink the reproduction to the smallest failing case before changing code.
3. Form one hypothesis at a time; inspect the relevant call path with `repo_map` and LSP references.
4. Use `git bisect run <command>` with a deterministic pass/fail script when a known-good and known-bad revision exist.
5. Confirm the first bad commit and explain the causal mechanism, not just the symptom.
6. Fix the root cause, then verify with the original reproduction plus the affected package suite.
7. Report the reproduction, bisect range/result, causal explanation, fix, and regression test.

## Verification
- The reproduction must fail before the fix and pass after it.
- A flaky failure needs repeated runs or race detector evidence; do not guess.
- Never reset or discard the user's worktree during bisect; use a temporary worktree or clean state checks.

## Output contract
- Reproduction command, failing evidence, bisected commit or causal chain, fix summary, verification commands.

## Do not
- Do not apply a workaround that masks the symptom without naming the underlying cause.
- Do not run destructive git commands without user approval.
