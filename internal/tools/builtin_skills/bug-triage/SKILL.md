---
name: bug-triage
description: Reproduce, localize, and explain a bug before fixing it.
---
# Bug Triage

Use when given a bug report, stack trace, failing test, or "it doesn't work".

## Procedure
1. Restate the observed behavior, expected behavior, and exact environment (OS, version, provider/model, command).
2. Reproduce with the smallest command. Capture exit code and full error text.
3. If not reproducible, list the assumptions that differ (config, cwd, env vars, credentials) and test them one at a time.
4. Localize: trace from the error site to the first incorrect state. Use `grep`, `repo_map`, and targeted reads; do not read the whole repo.
5. Form one hypothesis and design a discriminating check that would fail if the hypothesis is wrong.
6. Fix the root cause, not the symptom. Add a regression test that reproduces the original failure.
7. Report: root cause, minimal fix, verification commands, and any remaining uncertainty.

## Do not
- Do not "fix" by swallowing errors, adding retries, or widening a timeout without evidence.
- Do not claim a fix works without running the reproduction again.
