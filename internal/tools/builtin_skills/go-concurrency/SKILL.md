---
name: go-concurrency
description: Design and review goroutines, channels, contexts, and shared state safely.
---
# Go Concurrency

Use when adding goroutines, workers, caches, or any shared mutable state.

## Procedure
1. Define ownership: which goroutine writes each piece of state? Prefer one owner plus messages.
2. Pass `context.Context` through every blocking call; respect cancellation and deadlines.
3. Bound concurrency with a semaphore or worker pool. Never spawn one goroutine per untrusted item.
4. Close channels from the sender only. Document who closes and who waits.
5. Protect maps and counters with a mutex or use `sync.Map` only for disjoint key workloads.
6. Run `go test -race -count=1 ./...`; add a deterministic test with `sync.WaitGroup` or errgroup.
7. Check for leaks: every started goroutine must have a termination path, including error paths.
8. Avoid `time.Sleep` in production logic; use timers, contexts, or condition variables.

## Review checklist
- [ ] No send on a closed channel.
- [ ] No lock held across I/O or a callback.
- [ ] Errors from workers are collected, not dropped.
- [ ] Shutdown is idempotent and waits for cleanup.
