---
name: tdd-workflow
description: Test-driven development red-green-refactor workflow: write a failing test first, implement the minimal fix, then refactor with the suite green.
version: "1.0.0"
globs:
  - "**/*_test.go"
  - "**/*_test.*"
  - "**/*.spec.*"
  - "tests/**"
paths:
  - "internal/"
  - "src/"
  - "tests/"
allowed-tools:
  - read_file
  - edit_file
  - multi_edit
  - write_file
  - grep
  - glob
  - bash
  - diagnostics
  - repo_map
  - todo_write
---
# TDD Workflow

Use when implementing a behavior change test-first, fixing a bug with a regression test, or asked for red-green-refactor TDD.

## Procedure
1. Read the relevant code, existing tests, and the closest callers; state the public behavior in one sentence.
2. Write the smallest failing test that captures the requested behavior or bug. Run only that package/test and record the exact failure message.
3. Confirm the test fails for the intended reason, not a compile error or missing fixture.
4. Implement the minimal production change that makes the test pass. Avoid speculative additions.
5. Run the targeted test, then the full affected package suite; fix regressions before continuing.
6. Refactor only while tests remain green; rerun after each structural change.
7. Report the red command, the green command, and the final full-suite result.

## Verification
- The new test must fail when the production change is reverted or inverted.
- Cover one edge case when the bug class is likely to recur (empty, nil, boundary, error path).
- Never weaken or delete existing assertions to make the change pass.

## Output contract
- Behavior statement, failing test evidence, implementation summary, commands actually run.

## Do not
- Do not write production code before the failing test unless the user explicitly asks for implementation-first.
- Do not skip the red phase or claim a test failed without running it.
