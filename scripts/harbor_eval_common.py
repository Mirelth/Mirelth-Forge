#!/usr/bin/env python3
"""Shared helpers for the tiered Harbor evaluation scripts (L0/L1/L2 + comparison)."""

from __future__ import annotations

import os
import shlex
import shutil
import subprocess
import sys
from pathlib import Path
from typing import Any, Iterable

REPO_ROOT = Path(__file__).resolve().parents[1]
DEFAULT_DATASET = "terminal-bench@2.0"
DEFAULT_BASELINE = REPO_ROOT / "docs" / "eval-baselines" / "terminal-bench-2.0-v1.0.0.json"
FORGE_AGENT = "eval.harbor.forge_agent:ForgeAgent"


def find_harbor_bin(explicit: str | None = None) -> str:
    """Locate the Harbor CLI on PATH or in uv's default bin directory."""
    if explicit:
        return explicit
    env_bin = os.environ.get("HARBOR_BIN")
    if env_bin:
        return env_bin
    found = shutil.which("harbor")
    if found:
        return found
    for candidate in (
        Path.home() / ".local" / "bin" / "harbor.exe",
        Path.home() / ".local" / "bin" / "harbor",
    ):
        if candidate.is_file():
            return str(candidate)
    return "harbor"


def harbor_env(extra: dict[str, str] | None = None, repo_root: Path | None = None) -> dict[str, str]:
    """Environment for running Harbor with the repo's ForgeAgent importable."""
    env = dict(os.environ)
    root = str((repo_root or REPO_ROOT).resolve())
    existing = env.get("PYTHONPATH", "")
    parts = [p for p in existing.split(os.pathsep) if p]
    if root not in parts:
        parts.insert(0, root)
    env["PYTHONPATH"] = os.pathsep.join(parts)
    if extra:
        env.update(extra)
    return env


def format_command(cmd: Iterable[str]) -> str:
    return shlex.join([str(part) for part in cmd])


def resolve_harbor_agent(agent: str) -> str:
    """Built-in Harbor agent names pass through; custom import paths need PYTHONPATH."""
    if ":" in agent:
        return agent
    return agent


def build_harbor_run_command(
    *,
    model: str,
    dataset: str = DEFAULT_DATASET,
    agent: str = FORGE_AGENT,
    agent_kwargs: dict[str, Any] | None = None,
    task_names: Iterable[str] | None = None,
    n_tasks: int | None = None,
    n_concurrent: int = 4,
    n_samples: int = 1,
    timeout_multiplier: float = 1.0,
    agent_timeout_multiplier: float | None = None,
    verifier_timeout_multiplier: float | None = None,
    jobs_dir: str = "jobs",
    job_name: str | None = None,
    harbor_bin: str | None = None,
    extra_args: Iterable[str] | None = None,
) -> list[str]:
    """Build a `harbor run` command line.

    ``agent_kwargs`` are passed as repeated ``--ak key=value`` flags. Task
    filters use exact ``--include-task-name`` globs so the selected task list is
    reproduced identically across harnesses.
    """
    cmd: list[str] = [
        find_harbor_bin(harbor_bin),
        "run",
        "--dataset",
        dataset,
        "--agent",
        resolve_harbor_agent(agent),
        "--model",
        model,
        "--jobs-dir",
        str(jobs_dir),
        "--n-concurrent",
        str(n_concurrent),
        "--n-samples",
        str(n_samples),
    ]
    if job_name:
        cmd.extend(["--job-name", job_name])
    if timeout_multiplier is not None:
        cmd.extend(["--timeout-multiplier", f"{float(timeout_multiplier):g}"])
    if agent_timeout_multiplier is not None:
        cmd.extend(["--agent-timeout-multiplier", f"{float(agent_timeout_multiplier):g}"])
    if verifier_timeout_multiplier is not None:
        cmd.extend(["--verifier-timeout-multiplier", f"{float(verifier_timeout_multiplier):g}"])
    for key, value in (agent_kwargs or {}).items():
        cmd.extend(["--ak", f"{key}={value}"])
    names = [str(name) for name in (task_names or []) if str(name).strip()]
    for name in names:
        cmd.extend(["--include-task-name", name])
    if n_tasks is not None and not names:
        cmd.extend(["--n-tasks", str(int(n_tasks))])
    if extra_args:
        cmd.extend(str(a) for a in extra_args)
    return cmd


def forge_agent_kwargs(
    *,
    max_turns: int = 128,
    thinking: str = "medium",
    sandbox: bool = False,
    sandbox_network: bool = True,
    run_code: bool = False,
    defer_tools: bool = False,
) -> dict[str, str]:
    kwargs: dict[str, str] = {
        "max_turns": str(int(max_turns)),
        "thinking": str(thinking),
        "sandbox": "true" if sandbox else "false",
        "sandbox_network": "true" if sandbox_network else "false",
    }
    if run_code:
        kwargs["run_code"] = "true"
    if defer_tools:
        kwargs["defer_tools"] = "true"
    return kwargs


def run_command(
    cmd: list[str],
    *,
    env: dict[str, str] | None = None,
    cwd: Path | str | None = None,
    echo: bool = True,
) -> int:
    if echo:
        print(f"$ {format_command(cmd)}")
        sys.stdout.flush()
    proc = subprocess.run(cmd, env=env, cwd=str(cwd) if cwd else None)
    return proc.returncode


def latest_job_dir(
    jobs_root: Path | str,
    since: float | None = None,
    *,
    base: Path | None = None,
) -> Path | None:
    """Return the newest job directory (a child holding result.json).

    Relative paths are resolved against ``base`` (the repository root by
    default) because Harbor subprocesses run with cwd=REPO_ROOT; resolving
    against the caller's cwd would miss new jobs when invoked from elsewhere.
    """
    root = Path(jobs_root).expanduser()
    if not root.is_absolute():
        root = ((base or REPO_ROOT) / root).resolve()
    if not root.is_dir():
        return None
    candidates: list[tuple[float, Path]] = []
    for child in root.iterdir():
        if not child.is_dir() or child.name.startswith("."):
            continue
        result = child / "result.json"
        if not result.is_file():
            continue
        try:
            mtime = result.stat().st_mtime
        except OSError:
            continue
        if since is not None and mtime < since:
            continue
        candidates.append((mtime, child))
    if not candidates:
        return None
    candidates.sort()
    return candidates[-1][1]
