# Add Forge agent integration (zero-CGO single-binary agent)

> **Status before submitting:** this PR body is a template. Fill every `<...>`
> placeholder with real, observed values. Do not add benchmark scores until the
> live v1.1.0 scorecard and real ATIF sample exist; until then keep the
> "Pending live verification" section intact.

## Motivation

Forge is a zero-CGO static Go binary that runs as a single file with no in-container
Node.js/Python runtime or package-manager install step. Integrating it into Harbor
lets Harbor users run a harness that starts quickly in network-restricted or
offline sandboxes, with built-in approval/sandbox guardrails, PTC (`run_code`),
memory, and native telemetry (`forge-usage.json`, `forge.log`, ATIF
`trajectory.json`).

## What this PR adds

| File | Purpose |
| --- | --- |
| `<agent path, e.g. harbor/agents/installed/forge.py>` | `ForgeAgent` adapter: binary upload + version/commit gate, CLI args (`--tool-profile`, `--run-code`, `--defer-tools`), container env, usage accounting, ATIF export |
| `<test path, e.g. tests/agents/installed/test_forge.py>` | Offline unit tests (stubbed Harbor environment; no Docker/network required) |
| `<docs path, e.g. docs/agents/forge.md>` | Usage, `--ak` parameters, token accounting, ATIF export, limits |

Capabilities and behavior summary:

- `AgentCapabilities(atif=True)`; exports `agent/trajectory.json` from the Forge
  session snapshot/events after each trial.
- `install()` validates the uploaded Linux binary (`vcs.revision` against
  `expected_commit`, rejects dirty builds unless `allow_dirty_binary`, checks
  `forge --version` against `expected_version` inside the container).
- Default policy: `max_turns=128`, `thinking=medium`, `tool_profile=headless`,
  `sandbox=false`, `sandbox_network=true`, `run_code=false`, `defer_tools=false`.
- No third-party Python dependencies beyond Harbor itself.

## Verification

Forge repository commit: `<commit sha>` (bundle manifest: see `MANIFEST.txt`).

```text
# Paste actual output from:
python -m unittest <test module>
# or: python -m pytest <test path> -q
```

Offline test result at the source commit: `<N tests, OK / FAILED>`.

License: MIT (Forge). CLA/DCO sign-off: `<confirm upstream requirement>`.

## Pending live verification (do not fabricate)

- [ ] Real v1.1.0 Terminal-Bench 2.0 scorecard (`<passed>/89`, cost, cache tokens)
- [ ] Real ATIF trajectory sample validated by Harbor `TrajectoryValidator` and
      replayed with `harbor view jobs`
- [ ] Single-task smoke `harbor run --dataset terminal-bench@2.0 --agent <agent id> --n-tasks 1`
      with a real model gateway (command output: `<paste>`)
- [ ] Security/license review by Harbor maintainers

## Known limitations

- `base_url` capability is not enabled; confirm `BaseAgent.__init__` handling of
  `base_url` when `MODEL_CONNECTION is None` before enabling.
- Old sessions without structured tool calls synthesize `forge-log-N` tool calls
  from `forge.log` and note this in the trajectory.
- The default binary path points at `bin/forge-linux-<arch>`; pass
  `--ak binary_path=<path>` or set `FORGE_LINUX_BIN` unless that path exists.
