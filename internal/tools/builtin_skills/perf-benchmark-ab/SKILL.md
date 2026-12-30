---
name: perf-benchmark-ab
description: Performance optimization with controlled A/B benchmarks: baseline measurements, profiling, isolated change, statistical comparison, and regression guard.
version: "1.0.0"
globs:
  - "**/*_test.go"
  - "**/*bench*"
  - "benchmarks/**"
paths:
  - "benchmarks/"
  - "bench/"
  - "internal/"
allowed-tools:
  - read_file
  - edit_file
  - multi_edit
  - grep
  - glob
  - bash
  - repo_map
  - todo_write
---
# Perf Benchmark A/B

Use when asked to optimize performance, compare benchmark A/B results, profile CPU/memory/latency, or guard against a performance regression.

## Procedure
1. Define the target metric (latency, throughput, allocations, memory) and the exact workload.
2. Record a reproducible baseline with the existing benchmark/profile command; keep the machine, build flags, and input size fixed.
3. Profile to locate the actual bottleneck before editing code (pprof or equivalent).
4. Apply one isolated optimization at a time; avoid mixing refactor and optimization unless necessary.
5. Re-run the same benchmark with sufficient iterations (`-count`, `benchtime`) and report median and variance, not a single run.
6. Compare A/B with the same code path and verify correctness tests pass after the change.
7. Add or update a benchmark/regression guard when the optimization should stay protected.

## Verification
- An improvement is only claimed when repeated runs show a consistent delta outside noise.
- Correctness tests must pass; a faster wrong result is a regression.
- Never compare benchmarks run under different hardware load, flags, or input sizes.

## Output contract
- Metric and workload, baseline vs after numbers with variance, profile findings, changed files, correctness tests.

## Do not
- Do not cherry-pick a best single run or hide a regression in another metric.
- Do not optimize without measuring first.
