---
name: multi-repo-debug
description: Localize and fix bugs in large or multi-repo codebases with a reproduced failure, minimal scoped patch, and fresh verification.
---
# Multi-Repo Debug

Use when a bug, failing test, or CI failure sits in a large monorepo, a many-module repository, or spans multiple repositories/submodules.

## Procedure
1. Reproduce before editing: run the smallest failing test or build command, capture the exact exit code and error text, and record which repository/module owns the failure.
2. Map the code before touching it: use `repo_map`, `grep`, and manifest files (`go.mod`, `go.work`, `package.json`, `Cargo.toml`, `pom.xml`, workspace configs) to find the owning package and its public entry points.
3. Trace the call chain across repository boundaries with LSP definition/references and targeted reads. Keep a short evidence list of `path:line` and symbols; do not read whole trees.
4. Write one concrete hypothesis and a discriminating check that fails if the hypothesis is wrong. Confirm the failure is local to the owning module or caused by a contract mismatch at a dependency edge.
5. Patch the smallest surface that fixes the root cause in the owning repository. Read a file before editing it, preserve public contracts, and update direct callers or generated code only when the contract actually changed.
6. Verify in dependency order: targeted package tests first, then the owning module's full test/build command, then any downstream repository whose contract changed. Report each command with its exit result.
7. Summarize root cause, changed files with paths, verification commands/results, and residual risk or follow-ups.

## Guardrails
- Do not rewrite unrelated modules, vendor directories, or lockfiles to make a test pass.
- Do not edit benchmark tests or generated files by hand; fix the generator and regenerate.
- Do not claim success without fresh output from the reproduction and targeted tests.
- When two repositories disagree on a contract, inspect the callers and existing tests first; escalate genuine ambiguity instead of guessing.
