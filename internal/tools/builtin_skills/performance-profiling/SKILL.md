---
name: performance-profiling
description: Measure before optimizing; find the dominant cost and verify the improvement.
---
# Performance Profiling

Use when something is slow or memory-heavy.

## Procedure
1. Define the metric and target (latency p50/p95, allocations, throughput, binary size, startup time).
2. Reproduce with a fixed workload and record a baseline. Repeat enough times to see variance.
3. Profile: Go benchmarks (`go test -bench . -benchmem`), `pprof` CPU/heap, `trace`, or OS-level sampling.
4. Identify the dominant cost. Do not optimize a 2% path while a 60% path is untouched.
5. Change one thing. Re-measure with the same workload. Report before/after numbers.
6. Add a benchmark or regression test that would catch a reversal.
7. Check correctness and memory safety under `-race` after the change.

## Do not
- Do not call a result "faster" without numbers.
- Do not trade unbounded memory or complexity for a micro-optimization.
