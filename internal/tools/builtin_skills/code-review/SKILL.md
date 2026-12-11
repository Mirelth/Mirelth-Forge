---
name: code-review
description: Review a diff or pull request for correctness, security, concurrency, and missing tests.
---
# Code Review

Use when asked to review code, a diff, a PR, or a proposed change.

## Procedure
1. Establish scope: `git diff --stat`, `git diff`, or the PR patch. Read the changed files and their immediate callers.
2. Check correctness first: boundary conditions, error handling, nil/empty inputs, integer overflow, UTF-8 and path handling, Windows vs Unix behavior.
3. Check concurrency: shared state, lock ordering, goroutine leaks, context cancellation, races under `go test -race`.
4. Check security: untrusted input reaching paths/commands/HTML, secrets in logs, authorization bypass, prompt-injection exposure.
5. Check tests: does each new behavior have a test that fails before the change? Are failure paths covered?
6. Report findings ranked P0 (breaks users/security) → P1 (likely bug) → P2 (quality). Cite `file:line` and give a concrete failure scenario for every finding.
7. State explicitly when you found nothing in a category; do not invent issues.

## Output contract
- Findings first, most severe first.
- Each finding: severity, location, what breaks, minimal fix.
- Then a short "verified by" line naming commands you actually ran.

## Do not
- Do not approve based only on reading the diff if tests are available.
- Do not report style preferences as bugs.
