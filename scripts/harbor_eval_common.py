#!/usr/bin/env python3
"""Shared helpers for the tiered Harbor evaluation scripts (L0/L1/L2 + comparison)."""

from __future__ import annotations

import os
import platform
import shlex
import shutil
import subprocess
import sys
from pathlib import Path
from typing import Any, Iterable

REPO_ROOT = Path(__file__).resolve().parents[1]
if str(REPO_ROOT) not in sys.path:
    sys.path.insert(0, str(REPO_ROOT))

from eval.harbor.forge_agent import (  # noqa: E402
    ForgeBinaryValidationError,
    validate_forge_binary_identity,
    validate_forge_version_output,
)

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
    parts = [str(part) for part in cmd]
    if os.name == "nt":
        return subprocess.list2cmdline(parts)
    return shlex.join(parts)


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
    tool_profile: str | None = "headless",
    verify: str | None = None,
    sandbox: bool = False,
    sandbox_network: bool = True,
    run_code: bool = False,
    defer_tools: bool = False,
    agent_timeout_sec: int | float | str | None = None,
    binary_path: str | None = None,
    expected_version: str | None = None,
    expected_commit: str | None = None,
    allow_dirty_binary: bool = False,
) -> dict[str, str]:
    kwargs: dict[str, str] = {
        "max_turns": str(int(max_turns)),
        "thinking": str(thinking),
        "sandbox": "true" if sandbox else "false",
        "sandbox_network": "true" if sandbox_network else "false",
    }
    if tool_profile:
        kwargs["tool_profile"] = str(tool_profile)
    if verify:
        kwargs["verify"] = str(verify)
    if agent_timeout_sec not in (None, ""):
        kwargs["agent_timeout_sec"] = str(agent_timeout_sec)
    if run_code:
        kwargs["run_code"] = "true"
    if defer_tools:
        kwargs["defer_tools"] = "true"
    if binary_path:
        kwargs["binary_path"] = str(binary_path)
    if expected_version:
        kwargs["expected_version"] = str(expected_version)
    if expected_commit:
        kwargs["expected_commit"] = str(expected_commit)
    if allow_dirty_binary:
        kwargs["allow_dirty_binary"] = "true"
    return kwargs


def host_forge_arch() -> str:
    machine = platform.machine().strip().lower()
    if machine in {"x86_64", "amd64"}:
        return "amd64"
    if machine in {"aarch64", "arm64"}:
        return "arm64"
    return machine or "amd64"


def env_flag_enabled(name: str, env: dict[str, str] | None = None) -> bool:
    source = env if env is not None else os.environ
    raw = str(source.get(name, "")).strip().lower()
    return raw in {"1", "true", "yes", "on"}


def resolve_allow_dirty_binary(
    cli_value: bool | None, env: dict[str, str] | None = None
) -> bool:
    """Resolve allow_dirty_binary with CLI precedence over FORGE_ALLOW_DIRTY_BINARY."""
    if cli_value is not None:
        return bool(cli_value)
    return env_flag_enabled("FORGE_ALLOW_DIRTY_BINARY", env)


def default_linux_forge_bin(
    arch: str | None = None, repo_root: Path | str | None = None
) -> Path:
    """Return the Linux Forge binary path consumed by ForgeAgent by default."""
    env_bin = os.environ.get("FORGE_LINUX_BIN", "").strip()
    if env_bin:
        return Path(env_bin).expanduser()
    root = Path(repo_root) if repo_root is not None else REPO_ROOT
    return root / "bin" / f"forge-linux-{arch or host_forge_arch()}"


def git_head_commit(repo_root: Path | str | None = None) -> str | None:
    root = Path(repo_root) if repo_root is not None else REPO_ROOT
    try:
        proc = subprocess.run(
            ["git", "rev-parse", "HEAD"],
            cwd=str(root),
            capture_output=True,
            text=True,
            timeout=15,
        )
    except (OSError, subprocess.SubprocessError):
        return None
    if proc.returncode != 0:
        return None
    commit = proc.stdout.strip().lower()
    return commit or None


def validate_forge_entry_gate(
    binary_path: Path | str | None = None,
    *,
    repo_root: Path | str | None = None,
    expected_version: str | None = None,
    expected_commit: str | None = None,
    allow_dirty: bool = False,
    build_info_reader=None,
    version_runner=None,
) -> dict[str, Any]:
    """Strong evals entry gate: verify the Forge binary commit and version.

    - Requires the Linux binary to exist and embed ``vcs.revision`` matching the
      expected commit (defaults to ``git rev-parse HEAD`` of ``repo_root``).
    - Rejects binaries built from a dirty worktree unless ``allow_dirty``.
    - When the binary is runnable on this host (``.exe`` on Windows or any
      executable elsewhere), runs ``forge --version`` and validates the output
      against ``expected_version`` when supplied.
    """
    root = Path(repo_root) if repo_root is not None else REPO_ROOT
    binary = (
        Path(binary_path).expanduser()
        if binary_path
        else default_linux_forge_bin(repo_root=root)
    )
    resolved_commit = (expected_commit or "").strip()
    if not resolved_commit or resolved_commit.lower() == "head":
        resolved_commit = git_head_commit(root) or ""
        if not resolved_commit:
            raise ForgeBinaryValidationError(
                f"cannot resolve git HEAD for {root}; pass an explicit expected commit"
            )
    identity = validate_forge_binary_identity(
        binary,
        expected_version=expected_version,
        expected_commit=resolved_commit,
        allow_dirty=allow_dirty,
        build_info_reader=build_info_reader,
    )
    identity["repo_commit"] = resolved_commit

    runnable = True
    if os.name == "nt" and binary.suffix.lower() != ".exe":
        runnable = False
    elif version_runner is None and os.name != "nt" and not os.access(binary, os.X_OK):
        runnable = False
    if runnable:
        run = version_runner or subprocess.run
        try:
            proc = run(
                [str(binary), "--version"],
                capture_output=True,
                text=True,
                timeout=30,
            )
        except (OSError, subprocess.SubprocessError) as exc:
            raise ForgeBinaryValidationError(
                f"failed to run `{binary} --version`: {exc}"
            ) from exc
        if getattr(proc, "returncode", 1) != 0:
            raise ForgeBinaryValidationError(
                f"`{binary} --version` failed: "
                f"{(getattr(proc, 'stderr', '') or '').strip()[:200]}"
            )
        identity["version"] = validate_forge_version_output(
            getattr(proc, "stdout", None), expected_version=expected_version
        )
    else:
        identity["version"] = None
        identity["version_check"] = (
            "deferred to container install (binary not runnable on this host)"
        )
    return identity


def format_forge_identity(identity: dict[str, Any]) -> str:
    parts = [f"commit={identity.get('revision_short', '?')}"]
    if identity.get("version"):
        parts.append(f"version={identity['version']}")
    parts.append(f"modified={identity.get('modified')}")
    return " ".join(parts)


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
