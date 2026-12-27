# ADR: Agent Loop Control — Overflow Handoff and Synth v8 Execution-Loop Boundaries

- **Status**: Implemented (v1.1.0+ native loop default on; `FORGE_NATIVE_LOOP=0` fallback to Synth `ReActAgent` retained for `demo`/`mock` and rollback safety)
- **Date**: 2026-12-18 (updated 2026-12-27)
- **Related roadmap item**: P2-4 (`docs/roadmap-v1.1-plan.md`)
- **Related code**: `internal/runtime/native_loop.go`, `internal/runtime/engine_loop.go`, `internal/runtime/engine_compact.go`, `internal/runtime/handoff.go`, `internal/runtime/handoff_targets.go`, `internal/runtime/convergence.go`, `internal/runtime/convergence_shell.go`
- **Audited dependency**: `github.com/Mirelth/Mirelth-Synth/v8 v8.0.0` (Go module cache; module-relative paths below start at `synth/`)

## Context

Forge's main coding turn runs through Synth v8's `ReActAgent` (`CapabilityAgent.EventsSeq`). Two P2-4 questions had to be settled:

1. A single user turn that executes tools can overflow the model context window mid-turn (HTTP 413 / `ContextLengthExceeded`). Before P2-4, `RunTurn` could only reactively compact **before any tool executed**; once `toolCalls > 0`, the 413 was surfaced as an error and the partial turn was lost. The turn needs a lossless checkpoint handoff that continues remaining turns in a clean context, capped at 2 handoffs per turn.
2. Forge needs to know whether Synth v8 already schedules multiple `tool_calls` returned in one model round **concurrently**, and specifically whether there is true concurrent **read-only** execution — this determines whether v1.2 should keep delegating loop control to Synth or build a native agent loop inside Forge.

## Audit of Mirelth-Synth v8 tool-call scheduling

### 1. Multiple `tool_calls` in one round are executed serially by default

- Synth accumulates all tool calls of one assistant response into `Thought.ToolCalls` (`synth/internal/agent/react_reasoning.go:43-56,304-370`), then `runLoopTurn` hands the whole slice to `executeToolCalls` (`synth/internal/agent/react_loop_core.go:353`).
- `executeToolCalls` dispatches to the serial path unless **both** `a.config.ParallelToolExecution` is true and `len(toolCalls) > 1` (`synth/internal/agent/react_loop_tools.go:19-29`).
- `ParallelToolExecution` is defined on the internal `ReActConfig` with the comment "默认 false 保持向后兼容" (`synth/internal/agent/react_loop.go:93-99`). `sync`, `CapabilityAgent`, and `synth.NewAgent` never set it: `buildAgent` builds `ReActConfig` from only `Name`, `SystemPrompt`, `PromptTemplate`, `Model`, `MaxTurns`, `Temperature`, `SessionID`, `Lifecycle`, `Logger`, and `ReflectionSeverityThreshold` (`synth/internal/agent/new_agent.go:39-62`). A repository-wide grep over the Synth module finds no public `Option`, no `WithParallelToolExecution`, and no `CapabilityAgent` method exposing either field — only its declaration and its read in `react_loop_tools.go`.
- Forge constructs its agent with `synth.NewAgent` and the standard option list (`internal/runtime/engine_loop.go:156-187`), and never sets a parallel flag. Therefore **every multi-tool round in Forge executes strictly one tool call at a time**.

### 2. Synth's internal parallel mode is not read-only scheduling

`executeToolCallsParallel` (`synth/internal/agent/react_loop_tools.go:47-118`) does the following when the internal flag were enabled:

- launches one goroutine per tool call, bounded by a semaphore from `MaxParallelTools` (0 means **unlimited**), and waits on `sync.WaitGroup` (`react_loop_tools.go:55-105`);
- calls `executeSingleTool` for **every** tool regardless of read-only/mutating classification (`react_loop_tools.go:82-103`); there is no read-only gate, no per-path lock, and no approval-ordering split;
- emits `StreamEventToolCall` from inside each goroutine (`react_loop_tools.go:124`), so call-start event ordering is non-deterministic, while hooks/events/history/memory are replayed serially in original order after the wait (`react_loop_tools.go:107-116`);
- carries known HITL caveats: `synth/internal/agent/hitl/hitl.go:57-59` explicitly notes that concurrent tool goroutines calling `RequestInterrupt` can leave one goroutine blocked on a single response.

So even if the internal flag were reachable, it is a generic "run all tools concurrently" switch, not "true concurrent read-only execution". It would need Forge-side classification and locking to be safe.

### 3. Streaming rounds still use a second non-streaming call unless the provider implements an internal extension

Synth v8's `StreamingToolCallProvider` extension (`react_reasoning.go:43-56`) is an internal agent-package interface; Forge's `toolStreamProvider` (`internal/config/streamtools.go:103-203`) instead caches tool calls produced by one stream and answers the following `CallTools` from that cache, while other providers fall back to Stream followed by CallTools. This is functional but couples loop efficiency to provider-wrapper details rather than loop ownership.

### 4. Forge already has a narrow, safe concurrency primitive outside Synth's loop

- PTC / Goja `run_code` exposes `tools.parallel([{tool,args},...])` (`internal/tools/run_code.go:22,32`).
- `internal/ptc/bridge.go:291-370` runs only tools for which `Executor.ReadOnly(name)` is true on goroutines, bounded by `Limits.MaxParallel` (default `8`, `internal/ptc/ptc.go:28,121`), and rejects write/exec tools with a typed error.
- Forge's executor grants `ReadOnly` only to `read_file`, `grep`, `glob`, `list_dir`, and refuses parallel batches under `approval=all` so interactive confirmations stay serial (`internal/tools/ptc_bridge.go:72-81,129-137`).
- The guarded tool layer still applies its `rwBarrier` / per-path lock ordering (`internal/tools/registry_exec.go:428-450`), so even PTC read-only fan-out keeps approvals, snapshots, taint, and audit deterministic.

**Audit conclusion**: Synth v8 does **not** provide true concurrent read-only execution of multiple `tool_calls` in one round to Forge. Its default is serial; its optional parallel path is internal, unreachable from the public API, and not read-only-aware. Forge's only true concurrent read-only scheduling today is the explicit `tools.parallel` PTC primitive.

## P2-4 interim implementation (v1.1)

While the loop still runs on Synth, Forge keeps the handoff logic in its own turn driver:

- `internal/runtime/handoff.go` (and `handoff_targets.go`) adds `handoffRedlineProvider`, a provider middleware that estimates request tokens (`session.EstimateTokens`) before each request — counting messages, advertised tool schemas, and prompt-guard-injected tail reminders (the middleware sits inside `promptGuardProvider`) — and, once at least one tool call has executed in the current attempt, rejects a request at or above 90% of `Cfg.ContextLength` with an error carrying the `context_length_exceeded` marker. A real provider 413/`ContextLengthExceeded` is handled by the same classifier.
- In `engine_loop.go`, when `toolCalls > 0` and the attempt ends with a context overflow (real 413 or the 90% redline), `RunTurn`:
  1. builds a deterministic structured checkpoint summary with the four required sections — **原始目标**, **已修改文件清单**, **已确认事实**, **剩余步骤** (tool observations are captured from `StreamEventToolCall`/`StreamEventToolResult` and paired with `TodoStore` pending items; modified files are derived from `write_file`/`edit_file`/`apply_patch` plus shell redirection/`sed`/`perl -i`/`tee`/`cp`/`mv`/`gofmt -w`/`goimports -w`/`git apply`/`go mod tidy` and `run_code` JS/PTC, Python, Node, and bash scripts; when a successful mutating call yields no parseable path the list emits an honest caveat to verify the workspace instead of claiming no modifications; secrets are redacted; each section and each fact is byte-budgeted before assembly so all four sections always survive the 8 KiB cap, and any omitted earlier observations are marked as not persisted in the session archive branch);
  2. archives the current context path and inserts the summary via `Tree.Compact(summary, 0)`, re-syncs Synth Memory, rebuilds the Agent (`RebuildAgent`), and appends a continuation user node;
  3. re-enters `EventsSeq` with a continuation prompt in the clean context, capped at `maxTurnHandoffs = 2` per user turn. Cumulative `ToolCalls` are reported across attempts and already-executed tools are never replayed.
- The pre-existing tool-free reactive compaction path (`toolCalls == 0` → compact once and retry) is unchanged.

## Decision & implementation status: Forge-native standard agent loop

**Status (2026-12-27)**: Implemented ahead of schedule in `internal/runtime/native_loop.go` and enabled by default for non-`demo`/`mock` providers. Set `FORGE_NATIVE_LOOP=0` to fall back to Synth's `ReActAgent` if needed.

**Decision**: Forge builds a native agent-loop core inside `internal/runtime` to drive the main coding turn, replacing Synth's `ReActAgent` as the turn driver behind a feature flag first and removing the Synth loop dependency after parity. Forge will continue to consume Synth's provider adapters, tool registry/types, memory store, cost tracker, and hook interfaces as libraries; this is a loop-ownership change, not a rewrite of providers, tools, or memory.

### Why now

The audit shows the loop boundary is where Forge's remaining control gaps sit:

1. **Tool scheduling**: Synth gives no public, safe way to execute multiple read-only `tool_calls` from one model round concurrently. Forge needs a loop-level scheduler that batches read-only calls from one assistant response (still bounded, e.g. via `tools.parallel` semantics and `MaxParallel`), while mutations/exec/approval-sensitive calls stay strictly serial in original order.
2. **Mid-turn context control**: P2-4 handoff, P1-1 masking/projection, P1-2 phase convergence, and budget reminders currently live in provider middleware and `RunTurn` wrappers around Synth events. A native loop can own context budgeting, checkpoint handoff, compaction, and observation masking directly at turn boundaries instead of reconstructing state from opaque stream events (including the unexported tool-result event payload that forced reflection in the interim handoff tracker).
3. **Single-request rounds and event ordering**: The native loop can consume streaming `tool_calls` deltas and produce deterministic `tool_call` / `tool_result` ordering directly, removing the Stream-then-CallTools cache coupling and double-call fallback.
4. **Safety invariants**: Approval, taint marking, snapshots, read-only barriers, plan-mode gates, and verifier budgets are Forge-owned. Owning the loop makes the order "authorize → lock → snapshot → execute → taint/redact → observability" explicit rather than depending on Synth internal execution order.

### Scope of the native loop (v1.2)

- Model turn streaming/dispatch, token/thought/tool-call/tool-result/complete/error events with stable ordering.
- Read-only batch scheduling for multiple `tool_calls` in one round (explicit allowlist, bounded concurrency, deterministic result ordering), serial mutations/exec with existing guard/approval/snapshot semantics.
- Turn and session context budget: redline pre-check, structured checkpoint handoff (P2-4), reactive compaction (tool-free retry), auto-compaction triggers, observation masking hooks.
- Hooks/lifecycle/telemetry/cost/usage accounting parity with today's `RunTurn` behavior, including P2-3 verifier handoff and goal continuations.
- Reuse of Synth `Provider`, `ToolRegistry`, `Memory`, `CostTracker`, and hook types behind narrow Forge interfaces so the flag-off path keeps using Synth's `ReActAgent`.

### Alternatives considered

- **Enable Synth's internal parallel flag / fork Synth**: rejected. The flag is not exposed publicly, applies to all tools (not read-only only), has unbounded concurrency when `MaxParallelTools=0`, and has known HITL races; maintaining a fork also couples Forge to Synth internals.
- **Keep Synth loop and only use `tools.parallel`**: accepted as the v1.1 mitigation, but it requires the model to wrap work in `run_code` and does not solve mid-turn handoff/context ownership or general multi-tool scheduling.
- **Full rewrite including providers/tools/memory**: rejected for v1.2; too much migration risk and no benefit to the loop-control boundaries above.

### Consequences and exit criteria

- v1.1 ships P2-4 with the interim `RunTurn` handoff and 90% redline provider guard; no Synth fork and no model-visible behavior change for normal turns.
- v1.2 native-loop rollout is gated on: existing `internal/runtime` suite plus P1/P2 regression tests passing with the flag on; deterministic parallel read-only batch tests (including approval/read-only refusal); single-request streaming tool-call round test; handoff/compaction/masking parity tests; `CGO_ENABLED=0` build; and an evaluation check that tool-round latency/token use does not regress.
- Follow-up: track Synth public-API gaps found during the audit (no exported parallel option; `StreamEventToolResult.Data` concrete type not exported; HITL multi-goroutine caveat) for upstreaming or for the native loop replacement.
