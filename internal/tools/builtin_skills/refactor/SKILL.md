---
name: refactor
description: Restructure code without changing observable behavior.
---
# Safe Refactor

Use when asked to clean up, split, rename, or simplify code.

## Procedure
1. Pin behavior: identify existing tests and add characterization tests for uncovered paths before editing.
2. Define the target boundary in one sentence (what moves, what stays).
3. Make mechanical changes in small commits: rename, extract, inline, move. Do not mix behavior changes with refactors.
4. Keep public APIs and persisted formats stable unless the task explicitly changes them.
5. Run tests after each mechanical step; run `go vet` and the race detector for concurrency-adjacent code.
6. Diff the result and confirm no unrelated formatting churn.

## Acceptance
- Same inputs produce the same outputs and errors.
- No new public surface unless requested.
- Every moved symbol has exactly one definition and all imports still resolve.

## Do not
- Do not refactor and fix a bug in the same patch without calling it out.
- Do not rename exported identifiers that downstream users may import without a migration path.
