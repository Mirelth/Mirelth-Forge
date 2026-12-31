---
name: plan-and-spec
description: Turn a feature request or ambiguous change into an explicit implementation plan, spec, acceptance criteria, and risk list before editing code.
version: "1.0.0"
globs:
  - "docs/**/*.md"
  - "plans/**/*.md"
  - "**/*.md"
paths:
  - "docs/"
  - "plans/"
  - ".forge/"
allowed-tools:
  - read_file
  - write_file
  - edit_file
  - grep
  - glob
  - repo_map
  - lsp_symbols
  - todo_write
  - ask_user
---
# Plan and Spec

Use when the user asks for an implementation plan, design spec, acceptance criteria, or the task is too broad to start editing safely.

## Procedure
1. Gather constraints from the request, repository docs, existing interfaces, and tests; list unknowns explicitly.
2. Write a short spec: goal, non-goals, user-visible behavior, interfaces/contracts, data migration, and compatibility constraints.
3. Break the work into ordered, independently verifiable steps with one clear owner file or package per step.
4. For each step list acceptance evidence: test name, command, fixture, or manual check.
5. Call out risks, rollback strategy, and decisions that need user confirmation instead of guessing.
6. Keep the plan proportional: a small change needs a few bullets, not a multi-page document.
7. Only start implementation after the plan is clear; ask focused questions when a decision is genuinely user-owned.

## Verification
- Every acceptance criterion must be observable and testable.
- Non-goals must prevent scope creep and be stated explicitly.
- Existing tests or contracts that must not regress are named.

## Output contract
- Goal, non-goals, ordered steps, acceptance checks, risks/rollback, open questions.

## Do not
- Do not invent requirements or hidden constraints not present in the request or repository.
- Do not produce a plan that skips verification or lacks concrete file references.
