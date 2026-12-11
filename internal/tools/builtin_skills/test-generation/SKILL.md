---
name: test-generation
description: Add focused regression tests for new behavior and edge cases.
---
# Test Generation

Use when a change needs tests or coverage is thin.

## Procedure
1. Identify the public behavior and the smallest input that exercises it.
2. Write a failing test first when the code already exists; confirm it fails for the expected reason.
3. Cover: happy path, empty/nil input, boundary values, error paths, and platform-specific branches.
4. Prefer table-driven tests; keep each case independently diagnosable.
5. Avoid sleeping, real network, and wall-clock dependence. Use `t.TempDir()`, fake clocks, and `httptest`.
6. Run the narrow package first (`go test ./internal/<pkg>`), then the full suite.
7. Report the exact commands and pass/fail counts.

## Quality bar
- A test must fail when the behavior is removed or inverted.
- No assertions on incidental formatting unless that formatting is the contract.
- Tests must pass on Windows, macOS, and Linux; guard OS-specific expectations.

## Do not
- Do not weaken an existing test to make a change pass.
- Do not add t.Skip without stating the condition and the follow-up.
