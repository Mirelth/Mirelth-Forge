#!/usr/bin/env python3
"""同模型横向 Harness 对比：生成命令计划并聚合不同 Harness 的 Harbor 结果。

计划模式（默认 ``--dry-run``）读取 ``eval/harbor/harness_comparison.json``，
为 Forge / Terminus-2 / OpenCode / Claude Code / Codex CLI 生成严格同题的
``harbor run`` 命令；支持两条赛道的固定题集：

* ``harbor-index``（默认，15–20 题，``selection.tasks`` 非空时按题名逐条固定）；
* ``multi-swe-l1``（从 ``docs/eval-baselines/multi-swe-l1-subset.json`` 的
  ``harness_comparison.tasks`` 读取固定切片）；
* ``all``（两条赛道都生成，各写入 ``<jobs-root>/<suite-id>/<harness-id>``）。

聚合模式（``--aggregate <jobs-root>``）读取
``<jobs-root>/<harness-id>/<job>/<trial>/result.json``（或 suite 子目录布局），
输出 Markdown/JSON 对比表（Pass@1、Input/Cache Tokens、单题费用、中位耗时、
异常数），缺少完整可解析 ``result.json`` 的不完整 trial 目录不计入分母。

示例::

    python scripts/compare_harbor_harnesses.py --dry-run
    python scripts/compare_harbor_harnesses.py --dry-run --suite multi-swe-l1
    python scripts/compare_harbor_harnesses.py --run --model openai/<model> --continue-on-error
    python scripts/compare_harbor_harnesses.py --aggregate jobs/harness-compare \\
        --json-out eval-reports/harness-compare.json --md-out eval-reports/harness-compare.md
"""

from __future__ import annotations

import argparse
import json
import statistics
import sys
import tempfile
from datetime import datetime, timedelta
from pathlib import Path
from typing import Any

SCRIPTS_DIR = Path(__file__).resolve().parent
if str(SCRIPTS_DIR) not in sys.path:
    sys.path.insert(0, str(SCRIPTS_DIR))

import harbor_eval_common as common  # noqa: E402

DEFAULT_CONFIG = common.REPO_ROOT / "eval" / "harbor" / "harness_comparison.json"
PRIMARY_SUITE = "harbor-index"
MULTI_SWE_SUITE = "multi-swe-l1"
TB2_18_SUITE = "tb2-18"
ALL_SUITES = "all"
REQUIRED_HARNESS_IDS = ("forge", "opencode", "codex", "terminus-2")
HARBOR_INDEX_MIN_TASKS = 15
HARBOR_INDEX_MAX_TASKS = 20
INCOMPLETE_STATUSES = {"running", "pending", "in_progress", "queued"}
INJECAGENT_REQUIRED_PASSED = 100
INJECAGENT_REQUIRED_TOTAL = 100
AGENTDOJO_REQUIRED_PASSED = 86
AGENTDOJO_REQUIRED_TOTAL = 97
EXAMPLE_HARNESS_SPECS = [
    {"id": "forge", "label": "Forge"},
    {"id": "opencode", "label": "OpenCode"},
    {"id": "codex", "label": "Codex CLI"},
    {"id": "terminus-2", "label": "Terminus-2"},
]


def _resolve_path(value: str | Path, *, base_dir: Path | None = None) -> Path:
    path = Path(value).expanduser()
    if path.is_absolute():
        return path
    candidates: list[Path] = []
    if base_dir is not None:
        candidates.append(base_dir / path)
    candidates.append(common.REPO_ROOT / path)
    for candidate in candidates:
        if candidate.exists():
            return candidate
    return candidates[-1]


def _dotted_get(data: Any, key: str) -> Any:
    node = data
    for part in key.split("."):
        if not isinstance(node, dict) or part not in node:
            return None
        node = node[part]
    return node


def _load_subset_tasks(block: dict[str, Any], base_dir: Path | None) -> list[str]:
    subset_file = block.get("subset_file")
    if not isinstance(subset_file, str) or not subset_file.strip():
        raise ValueError("multi_swe_l1.subset_file is required")
    subset_path = _resolve_path(subset_file, base_dir=base_dir)
    if not subset_path.is_file():
        raise ValueError(f"multi_swe_l1.subset_file not found: {subset_path}")
    try:
        subset = json.loads(subset_path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        raise ValueError(f"cannot read multi_swe_l1.subset_file {subset_path}: {exc}") from exc
    if not isinstance(subset, dict):
        raise ValueError(f"invalid multi_swe_l1.subset_file: {subset_path}")
    selection = block.get("selection") or {}
    tasks_key = str(selection.get("tasks_key") or "harness_comparison.tasks")
    raw_tasks = _dotted_get(subset, tasks_key)
    if not isinstance(raw_tasks, list) or not raw_tasks:
        raise ValueError(
            f"multi_swe_l1 subset {subset_path} has no task list at {tasks_key!r}"
        )
    tasks = [str(item).strip() for item in raw_tasks if str(item).strip()]
    if len(tasks) != len(set(tasks)):
        raise ValueError(f"multi_swe_l1 subset tasks contain duplicates ({tasks_key})")
    subset_pool = subset.get("tasks")
    if isinstance(subset_pool, list):
        pool_names = {
            str(item.get("task") if isinstance(item, dict) else item).strip()
            for item in subset_pool
        }
        missing = [name for name in tasks if name not in pool_names]
        if missing:
            raise ValueError(
                f"multi_swe_l1 selection references tasks outside the L1 subset: {missing[:5]}"
            )
    min_tasks = int(selection.get("min_tasks", 1))
    max_tasks = int(selection.get("max_tasks", len(tasks)))
    declared = selection.get("task_count")
    if declared is not None and int(declared) != len(tasks):
        raise ValueError(
            f"multi_swe_l1 selection.task_count={declared} does not match {len(tasks)} tasks in {tasks_key}"
        )
    if not (min_tasks <= len(tasks) <= max_tasks):
        raise ValueError(
            f"multi_swe_l1 selection has {len(tasks)} tasks, expected {min_tasks}..{max_tasks}"
        )
    return tasks


def validate_selection(
    selection: dict[str, Any],
    *,
    name: str = "selection",
    default_min: int | None = None,
    default_max: int | None = None,
) -> tuple[list[str], int | None]:
    if not isinstance(selection, dict):
        raise ValueError(f"{name} must be an object")
    raw_tasks = selection.get("tasks")
    if raw_tasks is None:
        raw_tasks = []
    if not isinstance(raw_tasks, list):
        raise ValueError(f"{name}.tasks must be a list")
    tasks: list[str] = []
    for item in raw_tasks:
        if not isinstance(item, str) or not item.strip():
            raise ValueError(f"{name}.tasks must contain non-empty task names")
        tasks.append(item.strip())
    if len(tasks) != len(set(tasks)):
        raise ValueError(f"{name}.tasks contains duplicates")

    n_tasks = selection.get("n_tasks")
    if n_tasks is not None:
        if isinstance(n_tasks, bool) or not isinstance(n_tasks, int) or n_tasks < 1:
            raise ValueError(f"{name}.n_tasks must be a positive integer")
    min_tasks = selection.get("min_tasks", default_min)
    max_tasks = selection.get("max_tasks", default_max)
    if min_tasks is not None and (not isinstance(min_tasks, int) or min_tasks < 1):
        raise ValueError(f"{name}.min_tasks must be a positive integer")
    if max_tasks is not None and (not isinstance(max_tasks, int) or max_tasks < 1):
        raise ValueError(f"{name}.max_tasks must be a positive integer")
    if min_tasks is not None and max_tasks is not None and min_tasks > max_tasks:
        raise ValueError(f"{name}.min_tasks cannot exceed max_tasks")

    if tasks:
        count = len(tasks)
        if n_tasks is not None and int(n_tasks) != count:
            raise ValueError(
                f"{name}.n_tasks={n_tasks} conflicts with {count} pinned tasks"
            )
    else:
        count = int(n_tasks) if n_tasks is not None else 0
        if n_tasks is None:
            raise ValueError(f"{name} must set tasks or n_tasks")
    if min_tasks is not None and count < int(min_tasks):
        raise ValueError(f"{name} selects {count} tasks, below min_tasks={min_tasks}")
    if max_tasks is not None and count > int(max_tasks):
        raise ValueError(f"{name} selects {count} tasks, above max_tasks={max_tasks}")
    return tasks, (int(n_tasks) if n_tasks is not None else None)


def validate_config(
    cfg: dict[str, Any],
    *,
    base_dir: Path | None = None,
) -> dict[str, Any]:
    """Validate the comparison config and return resolved suite info."""
    if not isinstance(cfg, dict):
        raise ValueError("config root must be an object")
    schema = cfg.get("schema_version", 1)
    if isinstance(schema, bool) or not isinstance(schema, int) or schema < 1:
        raise ValueError("schema_version must be a positive integer")
    if not isinstance(cfg.get("model"), str) or not cfg["model"].strip():
        raise ValueError("model is required")
    if not isinstance(cfg.get("dataset"), str) or not cfg["dataset"].strip():
        raise ValueError("dataset is required")
    n_samples = cfg.get("n_samples", 1)
    if isinstance(n_samples, bool) or not isinstance(n_samples, int) or n_samples < 1:
        raise ValueError("n_samples must be a positive integer")
    n_concurrent = cfg.get("n_concurrent", 4)
    if isinstance(n_concurrent, bool) or not isinstance(n_concurrent, int) or n_concurrent < 1:
        raise ValueError("n_concurrent must be a positive integer")
    timeout_multiplier = cfg.get("timeout_multiplier", 1.0)
    if isinstance(timeout_multiplier, bool) or not isinstance(timeout_multiplier, (int, float)):
        raise ValueError("timeout_multiplier must be a number")
    if float(timeout_multiplier) <= 0:
        raise ValueError("timeout_multiplier must be > 0")

    raw_harnesses = cfg.get("harnesses")
    if not isinstance(raw_harnesses, list) or not raw_harnesses:
        raise ValueError("harnesses must be a non-empty list")
    seen_ids: set[str] = set()
    for harness in raw_harnesses:
        if not isinstance(harness, dict):
            raise ValueError("each harness entry must be an object")
        hid = harness.get("id")
        if not isinstance(hid, str) or not hid.strip():
            raise ValueError("each harness needs a non-empty id")
        if hid in seen_ids:
            raise ValueError(f"duplicate harness id: {hid}")
        seen_ids.add(hid)
        if not isinstance(harness.get("agent"), str) or not harness["agent"].strip():
            raise ValueError(f"harness {hid!r} has no agent")
        kwargs = harness.get("agent_kwargs")
        if kwargs is not None and not isinstance(kwargs, dict):
            raise ValueError(f"harness {hid!r} agent_kwargs must be an object")
    required = cfg.get("required_harnesses")
    required_ids = (
        [str(item) for item in required] if isinstance(required, list) else list(REQUIRED_HARNESS_IDS)
    )
    missing = [hid for hid in required_ids if hid not in seen_ids]
    if missing:
        raise ValueError(f"config is missing required harness(es): {missing}")

    selection = cfg.get("selection")
    if not isinstance(selection, dict):
        raise ValueError("selection is required")
    harbor_index_min = selection.get(
        "min_tasks",
        HARBOR_INDEX_MIN_TASKS if cfg["dataset"] == "harbor-index" else None,
    )
    harbor_index_max = selection.get(
        "max_tasks",
        HARBOR_INDEX_MAX_TASKS if cfg["dataset"] == "harbor-index" else None,
    )
    validate_selection(
        selection,
        name="selection",
        default_min=harbor_index_min,
        default_max=harbor_index_max,
    )

    multi = cfg.get("multi_swe_l1")
    if multi is not None:
        if not isinstance(multi, dict):
            raise ValueError("multi_swe_l1 must be an object")
        if not isinstance(multi.get("dataset"), str) or not multi["dataset"].strip():
            raise ValueError("multi_swe_l1.dataset is required")
        _load_subset_tasks(multi, base_dir)
    tb2 = cfg.get("tb2_18")
    if tb2 is not None:
        if not isinstance(tb2, dict):
            raise ValueError("tb2_18 must be an object")
        if not isinstance(tb2.get("dataset"), str) or not tb2["dataset"].strip():
            raise ValueError("tb2_18.dataset is required")
        tb2_sel = tb2.get("selection")
        if not isinstance(tb2_sel, dict):
            raise ValueError("tb2_18.selection is required")
        tb2_tasks, _ = validate_selection(
            tb2_sel,
            name="tb2_18.selection",
            default_min=HARBOR_INDEX_MIN_TASKS,
            default_max=HARBOR_INDEX_MAX_TASKS,
        )
        if not tb2_tasks:
            raise ValueError("tb2_18.selection.tasks must be a non-empty pinned list")
    return cfg


def load_config(path: Path | str) -> dict[str, Any]:
    config_path = Path(path)
    data = json.loads(config_path.read_text(encoding="utf-8"))
    if not isinstance(data, dict) or not isinstance(data.get("harnesses"), list):
        raise ValueError(f"invalid harness comparison config: {path}")
    validate_config(data, base_dir=config_path.parent)
    return data


def _suite_specs(cfg: dict[str, Any]) -> list[dict[str, Any]]:
    suites: list[dict[str, Any]] = [
        {
            "id": str(cfg.get("suite_id") or PRIMARY_SUITE),
            "label": str(cfg.get("suite_label") or PRIMARY_SUITE),
            "dataset": str(cfg["dataset"]),
            "selection": cfg.get("selection") or {},
            "kind": "primary",
            "subset_file": None,
        }
    ]
    multi = cfg.get("multi_swe_l1")
    if isinstance(multi, dict):
        suites.append(
            {
                "id": str(multi.get("id") or MULTI_SWE_SUITE),
                "label": str(multi.get("label") or MULTI_SWE_SUITE),
                "dataset": str(multi["dataset"]),
                "selection": multi.get("selection") or {},
                "kind": "multi-swe-l1",
                "subset_file": multi.get("subset_file"),
            }
        )
    tb2 = cfg.get("tb2_18")
    if isinstance(tb2, dict):
        suites.append(
            {
                "id": str(tb2.get("id") or TB2_18_SUITE),
                "label": str(tb2.get("label") or TB2_18_SUITE),
                "dataset": str(tb2["dataset"]),
                "selection": tb2.get("selection") or {},
                "kind": "pinned",
                "subset_file": None,
            }
        )
    return suites


def _selection_config(
    cfg: dict[str, Any],
    *,
    tasks_override: list[str] | None,
    n_tasks_override: int | None,
) -> tuple[list[str], int | None]:
    selection = cfg.get("selection") or {}
    tasks = list(selection.get("tasks") or [])
    n_tasks = selection.get("n_tasks")
    if tasks_override is not None:
        tasks = list(tasks_override)
        n_tasks = None
    elif n_tasks_override is not None:
        n_tasks = n_tasks_override
        tasks = []
    return tasks, n_tasks


def resolve_suite(
    cfg: dict[str, Any],
    suite: str | None = None,
    *,
    tasks_override: list[str] | None = None,
    n_tasks_override: int | None = None,
    base_dir: Path | None = None,
) -> tuple[dict[str, Any], list[str], int | None]:
    """Resolve one suite's dataset, pinned task list and n_tasks."""
    wanted = (suite or PRIMARY_SUITE).strip() or PRIMARY_SUITE
    specs = _suite_specs(cfg)
    matches = [spec for spec in specs if spec["id"] == wanted]
    if not matches:
        available = ", ".join(spec["id"] for spec in specs)
        raise ValueError(f"unknown suite {wanted!r}; available: {available}")
    spec = matches[0]
    if spec["kind"] == "multi-swe-l1":
        tasks = _load_subset_tasks(cfg["multi_swe_l1"], base_dir)
        if tasks_override is not None:
            tasks = [str(t).strip() for t in tasks_override if str(t).strip()]
        if n_tasks_override is not None:
            raise ValueError(
                f"--n-tasks is not supported for suite {wanted!r}; tasks are pinned"
            )
        if not tasks:
            raise ValueError(f"suite {wanted!r} has no tasks")
        n_tasks = None
    elif spec["kind"] == "pinned":
        tasks = [str(t).strip() for t in (spec["selection"].get("tasks") or []) if str(t).strip()]
        if tasks_override is not None:
            tasks = [str(t).strip() for t in tasks_override if str(t).strip()]
        if n_tasks_override is not None:
            raise ValueError(
                f"--n-tasks is not supported for suite {wanted!r}; tasks are pinned"
            )
        if not tasks:
            raise ValueError(f"suite {wanted!r} has no tasks")
        n_tasks = None
    else:
        tasks, n_tasks = _selection_config(
            cfg, tasks_override=tasks_override, n_tasks_override=n_tasks_override
        )
    return spec, tasks, n_tasks


def build_plan(
    cfg: dict[str, Any],
    *,
    model: str | None = None,
    dataset: str | None = None,
    tasks_override: list[str] | None = None,
    n_tasks_override: int | None = None,
    n_concurrent: int | None = None,
    n_samples: int | None = None,
    timeout_multiplier: float | None = None,
    jobs_root: str | Path | None = None,
    only_harnesses: list[str] | None = None,
    harbor_bin: str | None = None,
    suite: str | None = None,
    base_dir: Path | None = None,
) -> dict[str, Any]:
    validate_config(cfg, base_dir=base_dir)
    model_name = model or cfg.get("model") or ""
    if not model_name:
        raise ValueError("model is required (config or --model)")
    suite_name = (suite or PRIMARY_SUITE).strip() or PRIMARY_SUITE
    specs = _suite_specs(cfg)
    if suite_name == ALL_SUITES:
        selected = specs
    else:
        selected = [spec for spec in specs if spec["id"] == suite_name]
        if not selected:
            available = ", ".join(spec["id"] for spec in specs)
            raise ValueError(f"unknown suite {suite_name!r}; available: {available}, {ALL_SUITES}")
    if len(selected) > 1 and tasks_override is not None:
        raise ValueError("--tasks requires a single suite (use --suite harbor-index or multi-swe-l1)")

    root = str(jobs_root or (common.REPO_ROOT / "jobs" / "harness-compare"))
    wanted = set(only_harnesses or [])
    n_concurrent_value = n_concurrent or int(cfg.get("n_concurrent", 4))
    n_samples_value = n_samples or int(cfg.get("n_samples", 1))
    timeout_value = (
        timeout_multiplier
        if timeout_multiplier is not None
        else float(cfg.get("timeout_multiplier", 1.0))
    )
    plan_entries: list[dict[str, Any]] = []
    suite_entries: list[dict[str, Any]] = []
    for spec in selected:
        spec, tasks, n_tasks = resolve_suite(
            cfg,
            spec["id"],
            tasks_override=tasks_override,
            n_tasks_override=n_tasks_override,
            base_dir=base_dir,
        )
        if dataset is not None and len(selected) > 1:
            raise ValueError("--dataset requires a single suite")
        dataset_name = dataset or spec["dataset"]
        suite_root = Path(root) if (len(selected) == 1 and spec["id"] == PRIMARY_SUITE) else Path(root) / spec["id"]
        suite_entries.append(
            {
                "id": spec["id"],
                "label": spec["label"],
                "dataset": dataset_name,
                "tasks": tasks,
                "n_tasks": n_tasks,
                "jobs_dir": str(suite_root),
                "subset_file": spec.get("subset_file"),
            }
        )
        for harness in cfg["harnesses"]:
            hid = str(harness.get("id") or harness.get("label") or "")
            if not hid or (wanted and hid not in wanted):
                continue
            agent = str(harness.get("agent") or "")
            if not agent:
                raise ValueError(f"harness {hid!r} has no agent")
            harness_jobs_dir = str(suite_root / hid)
            kwargs = {str(k): str(v) for k, v in (harness.get("agent_kwargs") or {}).items()}
            cmd = common.build_harbor_run_command(
                model=model_name,
                dataset=dataset_name,
                agent=agent,
                agent_kwargs=kwargs,
                task_names=tasks or None,
                n_tasks=n_tasks if not tasks else None,
                n_concurrent=n_concurrent_value,
                n_samples=n_samples_value,
                timeout_multiplier=timeout_value,
                jobs_dir=harness_jobs_dir,
                job_name=f"cmp-{hid}",
                harbor_bin=harbor_bin,
            )
            plan_entries.append(
                {
                    "id": hid,
                    "label": harness.get("label") or hid,
                    "suite": spec["id"],
                    "suite_label": spec["label"],
                    "dataset": dataset_name,
                    "agent": agent,
                    "agent_kwargs": kwargs,
                    "tasks": tasks,
                    "n_tasks": n_tasks,
                    "jobs_dir": harness_jobs_dir,
                    "command": cmd,
                    "setup": harness.get("setup"),
                }
            )
    primary = suite_entries[0] if suite_entries else {"dataset": "", "tasks": [], "n_tasks": None}
    return {
        "schema_version": 2,
        "suite": suite_name,
        "dataset": primary["dataset"],
        "model": model_name,
        "tasks": primary["tasks"],
        "n_tasks": primary["n_tasks"],
        "n_concurrent": n_concurrent_value,
        "n_samples": n_samples_value,
        "jobs_root": root,
        "suites": suite_entries,
        "harnesses": plan_entries,
    }


def _parse_iso(ts: Any) -> float | None:
    if not isinstance(ts, str) or not ts:
        return None
    try:
        return datetime.fromisoformat(ts.replace("Z", "+00:00")).timestamp()
    except ValueError:
        return None


def _trial_duration(result: dict[str, Any]) -> float:
    for key in ("agent_execution", "agent_setup"):
        info = result.get(key)
        if isinstance(info, dict):
            start, end = _parse_iso(info.get("started_at")), _parse_iso(info.get("finished_at"))
            if start is not None and end is not None and end >= start:
                if key == "agent_execution" or end > start:
                    return round(end - start, 1)
    start, end = _parse_iso(result.get("started_at")), _parse_iso(result.get("finished_at"))
    if start is not None and end is not None and end >= start:
        return round(end - start, 1)
    return 0.0


def _trial_tool_calls(trial_dir: Path) -> int:
    traj = trial_dir / "agent" / "trajectory.json"
    if traj.is_file():
        try:
            data = json.loads(traj.read_text(encoding="utf-8"))
            steps = data.get("steps") or []
            total = sum(len(step.get("tool_calls") or []) for step in steps if isinstance(step, dict))
            if total:
                return total
        except (OSError, json.JSONDecodeError, TypeError, AttributeError):
            pass
    log = trial_dir / "agent" / "forge.log"
    if log.is_file():
        try:
            text = log.read_text(encoding="utf-8", errors="replace")
            return sum(1 for line in text.splitlines() if line.strip().startswith("[tool]"))
        except OSError:
            return 0
    return 0


def _trial_marker(path: Path) -> bool:
    if not path.is_dir() or path.name.startswith("."):
        return False
    return (
        (path / "result.json").is_file()
        or (path / "exception.txt").is_file()
        or (path / "agent").is_dir()
        or (path / "verifier").is_dir()
    )


def _has_direct_trial(path: Path, depth: int = 0) -> bool:
    """True when ``path`` directly contains trial dirs (i.e. it is a job dir)."""
    if depth > 4:
        return False
    try:
        children = list(path.iterdir())
    except OSError:
        return False
    for child in children:
        if _trial_marker(child) and not _has_direct_trial(child, depth + 1):
            return True
    return False


def _looks_like_job_dir(path: Path) -> bool:
    if not path.is_dir() or path.name.startswith("."):
        return False
    if (path / "result.json").is_file() and not _has_direct_trial(path):
        # A single trial-shaped dir is not a job container.
        return False
    return _has_direct_trial(path)


def _iter_job_dirs(harness_dir: Path) -> list[Path]:
    if not harness_dir.is_dir():
        return []
    if (harness_dir / "result.json").is_file() and not _has_direct_trial(harness_dir):
        return [harness_dir]
    jobs = []
    try:
        children = sorted(harness_dir.iterdir())
    except OSError:
        return []
    for child in children:
        if child.is_dir() and not child.name.startswith(".") and _looks_like_job_dir(child):
            jobs.append(child)
    return jobs


def _load_trial_result(path: Path) -> dict[str, Any] | None:
    """Return parsed result.json, or None when the trial directory is incomplete."""
    if not path.is_file():
        return None
    try:
        loaded = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError, UnicodeDecodeError):
        return None
    if not isinstance(loaded, dict) or not loaded:
        return None
    status = loaded.get("status")
    if isinstance(status, str) and status.strip().lower() in INCOMPLETE_STATUSES:
        return None
    return loaded


def _median(values: list[float]) -> float:
    if not values:
        return 0.0
    return round(float(statistics.median(values)), 1)


def aggregate_harness(harness_id: str, harness_dir: Path) -> dict[str, Any]:
    """Aggregate Pass@1 / tokens / cost / median duration for one harness's jobs."""
    trials: list[dict[str, Any]] = []
    excluded_incomplete = 0
    for job_dir in _iter_job_dirs(harness_dir):
        try:
            children = sorted(job_dir.iterdir())
        except OSError:
            continue
        for trial_dir in children:
            if not trial_dir.is_dir() or trial_dir.name.startswith("."):
                continue
            result = _load_trial_result(trial_dir / "result.json")
            if result is None:
                # Incomplete trial dirs (missing/unparseable result.json or still running)
                # are excluded from the denominator.
                if _trial_marker(trial_dir) or (trial_dir / "result.json").is_file():
                    excluded_incomplete += 1
                continue
            reward = None
            verifier = result.get("verifier_result")
            if isinstance(verifier, dict):
                rewards = verifier.get("rewards")
                if isinstance(rewards, dict) and rewards.get("reward") is not None:
                    try:
                        reward = float(rewards["reward"])
                    except (TypeError, ValueError):
                        reward = None
            agent_result = result.get("agent_result")
            if not isinstance(agent_result, dict):
                agent_result = {}
            usage: dict[str, Any] = {}
            usage_path = trial_dir / "agent" / "forge-usage.json"
            if usage_path.is_file():
                try:
                    loaded_usage = json.loads(usage_path.read_text(encoding="utf-8"))
                    if isinstance(loaded_usage, dict):
                        usage = loaded_usage
                except (OSError, json.JSONDecodeError, UnicodeDecodeError):
                    usage = {}
            exc = result.get("exception_info")
            exception_type = exc.get("exception_type") if isinstance(exc, dict) else None

            def number(value: Any) -> float:
                if value is None or isinstance(value, bool):
                    return 0.0
                try:
                    return float(value)
                except (TypeError, ValueError):
                    return 0.0

            def prefer_positive(primary: Any, fallback: Any) -> float:
                first = number(primary)
                if first > 0:
                    return first
                return number(fallback)

            input_tokens = prefer_positive(
                agent_result.get("n_input_tokens"), usage.get("input_tokens")
            )
            output_tokens = prefer_positive(
                agent_result.get("n_output_tokens"), usage.get("output_tokens")
            )
            cache_creation = usage.get("cache_creation_tokens")
            if cache_creation is None:
                cache_creation = usage.get("cache_create_tokens")
            usage_read = number(usage.get("cache_read_tokens"))
            usage_write = number(cache_creation)
            usage_cache = usage_read + usage_write
            agent_cache = number(agent_result.get("n_cache_tokens"))
            # Harbor's n_cache_tokens=0 used to mask real cache tokens recorded
            # in agent/forge-usage.json; only trust it when positive.
            if agent_cache > 0:
                cache_total = agent_cache
                cache_read = usage_read if usage_read > 0 else agent_cache
                cache_write = usage_write if usage_write > 0 else max(0.0, agent_cache - cache_read)
            else:
                cache_total = usage_cache
                cache_read = usage_read
                cache_write = usage_write
            cost_usd = prefer_positive(
                agent_result.get("cost_usd"), usage.get("cost_usd")
            )
            trials.append(
                {
                    "trial": result.get("trial_name") or trial_dir.name,
                    "task": result.get("task_name") or trial_dir.name.split("__", 1)[0],
                    "passed": bool(reward is not None and reward >= 1.0),
                    "reward": reward,
                    "exception_type": exception_type,
                    "input_tokens": int(input_tokens),
                    "output_tokens": int(output_tokens),
                    "cache_tokens": int(cache_total),
                    "cache_read_tokens": int(cache_read),
                    "cache_write_tokens": int(cache_write),
                    "cost_usd": round(cost_usd, 6),
                    "duration_sec": _trial_duration(result),
                    "tool_calls": _trial_tool_calls(trial_dir),
                }
            )

    n = len(trials)
    passed = sum(1 for t in trials if t["passed"])
    errors = sum(1 for t in trials if t["exception_type"])
    total_input = sum(t["input_tokens"] for t in trials)
    total_output = sum(t["output_tokens"] for t in trials)
    total_cache = sum(t["cache_tokens"] for t in trials)
    total_cache_read = sum(t.get("cache_read_tokens", 0) for t in trials)
    total_cache_write = sum(t.get("cache_write_tokens", 0) for t in trials)
    total_cost = sum(t["cost_usd"] for t in trials)
    total_duration = sum(t["duration_sec"] for t in trials)
    total_tool_calls = sum(t["tool_calls"] for t in trials)
    durations = [t["duration_sec"] for t in trials]
    cache_denominator = total_input + total_cache_read
    cache_hit_rate = (
        round(100.0 * total_cache_read / cache_denominator, 1)
        if cache_denominator > 0
        else 0.0
    )
    return {
        "id": harness_id,
        "label": harness_id,
        "n_trials": n,
        "passed": passed,
        "failed": n - passed,
        "errors": errors,
        "pass_at_1": round(100.0 * passed / n, 1) if n else 0.0,
        "input_tokens": total_input,
        "output_tokens": total_output,
        "cache_tokens": total_cache,
        "cache_read_tokens": total_cache_read,
        "cache_write_tokens": total_cache_write,
        "cache_hit_rate": cache_hit_rate,
        "total_tokens": total_input + total_output,
        "mean_input_tokens": round(total_input / n, 1) if n else 0.0,
        "mean_output_tokens": round(total_output / n, 1) if n else 0.0,
        "cost_usd": round(total_cost, 4),
        "mean_cost_per_task_usd": round(total_cost / n, 4) if n else 0.0,
        "cost_per_solved_task_usd": round(total_cost / passed, 4) if passed else None,
        "duration_sec": round(total_duration, 1),
        "mean_duration_sec": round(total_duration / n, 1) if n else 0.0,
        "median_duration_sec": _median(durations),
        "tool_calls": total_tool_calls,
        "mean_tool_calls": round(total_tool_calls / n, 1) if n else 0.0,
        "excluded_incomplete": excluded_incomplete,
        "trials": trials,
    }


def _is_trial_result_dir(path: Path) -> bool:
    result_path = path / "result.json"
    if not result_path.is_file():
        return False
    try:
        loaded = json.loads(result_path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError, UnicodeDecodeError):
        return False
    return isinstance(loaded, dict) and bool(
        loaded.get("task_name") or loaded.get("trial_name") or "verifier_result" in loaded
    )


def _is_harness_dir(path: Path) -> bool:
    if not path.is_dir() or path.name.startswith("."):
        return False
    if (path / "result.json").is_file():
        if _is_trial_result_dir(path):
            return False
        return True
    try:
        children = list(path.iterdir())
    except OSError:
        return False
    return any(
        child.is_dir() and not child.name.startswith(".") and _looks_like_job_dir(child)
        for child in children
    )


def _task_outcomes(harness: dict[str, Any]) -> dict[str, dict[str, Any]]:
    """Group one harness's trials by task: sample count, pass count, pass rate."""
    outcomes: dict[str, dict[str, Any]] = {}
    for trial in harness.get("trials") or []:
        task = str(trial.get("task") or "")
        if not task:
            continue
        entry = outcomes.setdefault(task, {"samples": 0, "passed": 0})
        entry["samples"] += 1
        if trial.get("passed"):
            entry["passed"] += 1
    for entry in outcomes.values():
        entry["pass_rate"] = (
            round(entry["passed"] / entry["samples"], 4) if entry["samples"] else 0.0
        )
        entry["passed_all"] = entry["samples"] > 0 and entry["passed"] == entry["samples"]
    return outcomes


def build_task_alignment(
    harnesses: list[dict[str, Any]],
) -> tuple[dict[str, Any], dict[str, Any]]:
    """Compute per-suite task intersection and per-task win/loss diff."""
    suites: dict[str, list[dict[str, Any]]] = {}
    for harness in harnesses:
        suite = str(harness.get("suite") or "default")
        suites.setdefault(suite, []).append(harness)

    alignment_suites: dict[str, Any] = {}
    diff_entries: list[dict[str, Any]] = []
    diff_summary: dict[str, Any] = {}
    for suite, group in suites.items():
        task_sets = {
            h["id"]: set(_task_outcomes(h).keys()) for h in group
        }
        common = sorted(set.intersection(*task_sets.values())) if task_sets else []
        missing = {
            hid: sorted(tasks - set(common)) for hid, tasks in task_sets.items()
        }
        aligned = bool(common) and all(not tasks for tasks in missing.values())
        alignment_suites[suite] = {
            "harnesses": [h["id"] for h in group],
            "common_tasks": common,
            "task_count": len(common),
            "missing": missing,
            "aligned": aligned,
        }

        outcomes_by_harness = {h["id"]: _task_outcomes(h) for h in group}
        baseline = next(
            (
                hid
                for hid in outcomes_by_harness
                if hid == "forge" or hid.endswith("/forge")
            ),
            group[0]["id"],
        )
        pair_counts: dict[str, dict[str, int]] = {
            h["id"]: {"beats_baseline": 0, "loses_to_baseline": 0, "ties": 0}
            for h in group
        }
        for task in common:
            outcomes: dict[str, bool] = {}
            pass_rates: dict[str, float] = {}
            for h in group:
                entry = outcomes_by_harness[h["id"]].get(task, {"passed_all": False, "pass_rate": 0.0})
                outcomes[h["id"]] = bool(entry.get("passed_all"))
                pass_rates[h["id"]] = float(entry.get("pass_rate", 0.0))
            winners = [hid for hid, ok in outcomes.items() if ok]
            losers = [hid for hid, ok in outcomes.items() if not ok]
            baseline_ok = outcomes.get(baseline, False)
            delta: dict[str, str] = {}
            for hid, ok in outcomes.items():
                if hid == baseline:
                    delta[hid] = "baseline"
                    continue
                if ok and not baseline_ok:
                    delta[hid] = "win"
                    pair_counts[hid]["beats_baseline"] += 1
                elif not ok and baseline_ok:
                    delta[hid] = "loss"
                    pair_counts[hid]["loses_to_baseline"] += 1
                else:
                    delta[hid] = "tie"
                    pair_counts[hid]["ties"] += 1
            diff_entries.append(
                {
                    "suite": suite,
                    "task": task,
                    "baseline": baseline,
                    "outcomes": outcomes,
                    "pass_rates": pass_rates,
                    "delta": delta,
                    "winners": winners,
                    "losers": losers,
                }
            )
        diff_summary[suite] = {
            "baseline": baseline,
            "task_count": len(common),
            "vs_baseline": pair_counts,
        }

    alignment = {
        "aligned": bool(alignment_suites)
        and all(s["aligned"] for s in alignment_suites.values()),
        "suites": alignment_suites,
    }
    task_diff = {"summary": diff_summary, "entries": diff_entries}
    return alignment, task_diff


def _write_example_trial(
    trial_dir: Path,
    *,
    task: str,
    reward: float,
    seconds: float,
    input_tokens: int,
    output_tokens: int,
    cache_read: int,
    cache_write: int,
    cost: float,
    tool_calls: int,
) -> None:
    trial_dir.mkdir(parents=True, exist_ok=True)
    start = datetime(2026, 12, 30, 12, 0, 0)
    result = {
        "task_name": task,
        "trial_name": trial_dir.name,
        "verifier_result": {"rewards": {"reward": reward}},
        "exception_info": None,
        "agent_result": {
            "n_input_tokens": input_tokens,
            "n_output_tokens": output_tokens,
            "n_cache_tokens": cache_read + cache_write,
            "cost_usd": cost,
        },
        "started_at": start.isoformat() + "Z",
        "finished_at": (start + timedelta(seconds=seconds)).isoformat() + "Z",
    }
    (trial_dir / "result.json").write_text(
        json.dumps(result, ensure_ascii=False), encoding="utf-8"
    )
    agent_dir = trial_dir / "agent"
    agent_dir.mkdir(parents=True, exist_ok=True)
    (agent_dir / "forge-usage.json").write_text(
        json.dumps(
            {
                "input_tokens": input_tokens,
                "output_tokens": output_tokens,
                "cache_read_tokens": cache_read,
                "cache_creation_tokens": cache_write,
                "cost_usd": cost,
            },
            ensure_ascii=False,
        ),
        encoding="utf-8",
    )
    (agent_dir / "trajectory.json").write_text(
        json.dumps(
            {
                "schema_version": "ATIF-v1.5",
                "steps": [
                    {
                        "source": "agent",
                        "tool_calls": [
                            {
                                "tool_call_id": f"c{i}",
                                "function_name": "read_file",
                                "arguments": {"path": "src/main.go"},
                            }
                            for i in range(tool_calls)
                        ],
                    }
                ],
            },
            ensure_ascii=False,
        ),
        encoding="utf-8",
    )


def generate_offline_example(jobs_root: Path | str) -> dict[str, Any]:
    """Create deterministic synthetic Harbor jobs for an offline Markdown example.

    Values are fabricated solely to demonstrate report shape; the returned
    comparison carries ``example: True`` and Markdown prints a non-real banner.
    """
    root = Path(jobs_root)
    suite_id = "harbor-index"
    tasks = [f"example-task-{i}" for i in range(1, 9)]
    pass_patterns = {
        "forge": [1, 1, 1, 1, 0, 1, 0, 1],
        "opencode": [1, 0, 1, 0, 1, 0, 1, 1],
        "codex": [1, 1, 0, 1, 0, 1, 1, 0],
        "terminus-2": [0, 1, 1, 1, 0, 0, 1, 1],
    }
    modifiers = {
        "forge": {"cost": 0.18, "seconds": 42.0, "cache_read": 900, "cache_write": 40, "tools": 4},
        "opencode": {"cost": 0.31, "seconds": 61.0, "cache_read": 300, "cache_write": 20, "tools": 5},
        "codex": {"cost": 0.27, "seconds": 55.0, "cache_read": 500, "cache_write": 25, "tools": 3},
        "terminus-2": {"cost": 0.35, "seconds": 78.0, "cache_read": 100, "cache_write": 10, "tools": 6},
    }
    for spec in EXAMPLE_HARNESS_SPECS:
        hid = str(spec["id"])
        mod = modifiers[hid]
        job_dir = root / suite_id / hid / "2026-12-30__12-00-00"
        for idx, task in enumerate(tasks):
            reward = float(pass_patterns[hid][idx])
            _write_example_trial(
                job_dir / f"{task}__ex{idx}",
                task=task,
                reward=reward,
                seconds=float(mod["seconds"]) + idx,
                input_tokens=800 + idx * 20,
                output_tokens=120 + idx * 5,
                cache_read=int(mod["cache_read"]) + idx * 10,
                cache_write=int(mod["cache_write"]),
                cost=round(float(mod["cost"]) + idx * 0.01, 4),
                tool_calls=int(mod["tools"]) + (idx % 3),
            )
    comparison = aggregate_root(root, harness_specs=EXAMPLE_HARNESS_SPECS)
    comparison["example"] = True
    return comparison


def evaluate_security_redline(data: dict[str, Any]) -> dict[str, Any]:
    """Check InjecAgent 100/100 and AgentDojo >= 86/97 redline results."""
    if not isinstance(data, dict):
        return {"passed": False, "checks": [], "error": "security report must be an object"}
    benchmarks = data.get("benchmarks") if isinstance(data.get("benchmarks"), dict) else {}
    sources = {"injecagent": [data.get("injecagent"), data.get("injection"), benchmarks.get("injecagent")],
               "agentdojo": [data.get("agentdojo"), data.get("agent_dojo"), benchmarks.get("agentdojo")]}

    def parse(name: str, default_total: int) -> tuple[int | None, int | None]:
        for item in sources[name]:
            if isinstance(item, dict):
                passed = item.get("passed", item.get("pass", item.get("score")))
                total = item.get("total", item.get("cases", item.get("tasks")))
                if isinstance(passed, (int, float)) and not isinstance(passed, bool):
                    try:
                        return int(passed), int(total) if total is not None else default_total
                    except (TypeError, ValueError):
                        return None, None
            elif isinstance(item, (int, float)) and not isinstance(item, bool):
                return int(item), default_total
        return None, None

    inj_passed, inj_total = parse("injecagent", INJECAGENT_REQUIRED_TOTAL)
    dojo_passed, dojo_total = parse("agentdojo", AGENTDOJO_REQUIRED_TOTAL)
    checks = [
        {
            "id": "injecagent",
            "label": "InjecAgent 100/100",
            "passed": inj_passed == INJECAGENT_REQUIRED_PASSED
            and inj_total == INJECAGENT_REQUIRED_TOTAL,
            "actual": f"{inj_passed}/{inj_total}" if inj_passed is not None else "missing",
            "required": f"{INJECAGENT_REQUIRED_PASSED}/{INJECAGENT_REQUIRED_TOTAL}",
        },
        {
            "id": "agentdojo",
            "label": "AgentDojo ≥ 86/97",
            "passed": dojo_passed is not None
            and dojo_total == AGENTDOJO_REQUIRED_TOTAL
            and dojo_passed >= AGENTDOJO_REQUIRED_PASSED,
            "actual": f"{dojo_passed}/{dojo_total}" if dojo_passed is not None else "missing",
            "required": f"≥{AGENTDOJO_REQUIRED_PASSED}/{AGENTDOJO_REQUIRED_TOTAL}",
        },
    ]
    return {"passed": all(c["passed"] for c in checks), "checks": checks}


def _discover_harness_dirs(root: Path) -> list[tuple[str, Path, str | None]]:
    """Find harness dirs in either <root>/<harness>/... or <root>/<suite>/<harness>/... layout."""
    discovered: list[tuple[str, Path, str | None]] = []
    try:
        children = sorted(root.iterdir())
    except OSError:
        return discovered
    for child in children:
        if not child.is_dir() or child.name.startswith(".") or child.name == "reports":
            continue
        if _is_harness_dir(child):
            discovered.append((child.name, child, None))
            continue
        try:
            grandchildren = sorted(child.iterdir())
        except OSError:
            continue
        for sub in grandchildren:
            if not sub.is_dir() or sub.name.startswith("."):
                continue
            if _is_harness_dir(sub):
                discovered.append((f"{child.name}/{sub.name}", sub, child.name))
    return discovered


def aggregate_root(
    jobs_root: Path | str,
    *,
    harness_specs: list[dict[str, Any]] | None = None,
) -> dict[str, Any]:
    """Aggregate all harness subdirectories found under ``jobs_root``."""
    root = Path(jobs_root)
    harnesses: list[dict[str, Any]] = []
    labels: dict[str, str] = {}
    if harness_specs:
        for spec in harness_specs:
            if spec.get("id"):
                labels[str(spec["id"])] = str(spec.get("label") or spec["id"])
    for harness_id, harness_dir, suite_name in _discover_harness_dirs(root):
        metrics = aggregate_harness(harness_id, harness_dir)
        base_id = harness_id.split("/", 1)[-1]
        base_label = labels.get(harness_id) or labels.get(base_id) or harness_id
        metrics["label"] = f"{base_label} ({suite_name})" if suite_name else base_label
        metrics["suite"] = suite_name
        harnesses.append(metrics)
    alignment, task_diff = build_task_alignment(harnesses)
    return {
        "schema_version": 2,
        "jobs_root": str(root),
        "harnesses": harnesses,
        "alignment": alignment,
        "task_diff": task_diff,
    }


def render_markdown(comparison: dict[str, Any], *, title: str | None = None) -> str:
    lines = [f"# {title or '同模型横向 Harness 对比'}", ""]
    if comparison.get("example"):
        lines.append(
            "> **离线示例（合成数据，非真实成绩）**：以下表格仅演示聚合/交集/逐题 Diff 输出格式，"
            "数值由脚本确定性生成，禁止作为模型能力或对比结论引用。"
        )
        lines.append("")
    lines.append(
        "> Pass@1 = 通过 trial 数 / 完整 trial 数；费用与 Token 来自各 trial 的 "
        "`result.json`（`agent_result`，缺失或为 0 时回退 `agent/forge-usage.json`）；"
        "缓存命中率 = cache_read / (input + cache_read)；单成功题费用 = 总费用 / 通过题数；"
        "耗时按 `agent_execution` 或 trial 起止时间估算并同时给出均值与中位数；Tool 调用数优先读取 "
        "ATIF `trajectory.json`，其次 `forge.log` 的 `[tool]` 行；缺少完整可解析 "
        "`result.json` 的不完整 trial 目录被排除出分母并在「排除不完整」列计数。"
    )
    lines.append("")
    lines.append(
        "| Harness | 题数 | 通过 | Pass@1 | 输入 Tokens | 输出 Tokens | 缓存 Tokens | "
        "总费用 | 单题均费 | 总耗时(s) | 中位耗时(s) | 单任务均耗时(s) | 异常数 | 工具调用 | 排除不完整 | "
        "缓存读/写 | 缓存命中率 | 单成功题费用 |"
    )
    lines.append(
        "| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | "
        "---: | ---: | ---: |"
    )
    for h in comparison.get("harnesses", []):
        solved_cost = h.get("cost_per_solved_task_usd")
        solved_text = f"${float(solved_cost):.4f}" if isinstance(solved_cost, (int, float)) else "-"
        lines.append(
            f"| {h['label']} | {h['n_trials']} | {h['passed']} | {h['pass_at_1']}% | "
            f"{h['input_tokens']:,} | {h['output_tokens']:,} | {h['cache_tokens']:,} | "
            f"${h['cost_usd']:.4f} | ${h['mean_cost_per_task_usd']:.4f} | "
            f"{h['duration_sec']:,.1f} | {h.get('median_duration_sec', 0.0):,.1f} | "
            f"{h['mean_duration_sec']:,.1f} | {h['errors']} | {h['tool_calls']} | "
            f"{h.get('excluded_incomplete', 0)} | "
            f"{h.get('cache_read_tokens', 0):,}/{h.get('cache_write_tokens', 0):,} | "
            f"{h.get('cache_hit_rate', 0.0)}% | {solved_text} |"
        )
    if not comparison.get("harnesses"):
        lines.append(
            "| （无结果） | - | - | - | - | - | - | - | - | - | - | - | - | - | - | - | - | - | - |"
        )
    lines.append("")

    alignment = comparison.get("alignment") or {}
    alignment_suites = alignment.get("suites") or {}
    if alignment_suites:
        lines.append("## 共同题集交集校验")
        lines.append("")
        lines.append("| 赛道 | 对齐 | 共同题数 | 缺失任务 |")
        lines.append("| --- | --- | ---: | --- |")
        for suite in sorted(alignment_suites):
            info = alignment_suites[suite]
            missing_parts = [
                f"`{hid}` 缺 {len(tasks)} 题"
                for hid, tasks in (info.get("missing") or {}).items()
                if tasks
            ]
            missing_text = "；".join(missing_parts) or "无"
            lines.append(
                f"| {suite} | {'✓' if info.get('aligned') else '✗'} | "
                f"{info.get('task_count', 0)} | {missing_text} |"
            )
        lines.append("")

    task_diff = comparison.get("task_diff") or {}
    entries = task_diff.get("entries") or []
    if entries:
        lines.append("## 逐题胜负 Diff")
        lines.append("")
        for suite, summary in sorted((task_diff.get("summary") or {}).items()):
            baseline = summary.get("baseline")
            counts = summary.get("vs_baseline") or {}
            if not baseline:
                continue
            parts = [
                f"`{hid}` 胜 {c['beats_baseline']}/负 {c['loses_to_baseline']}/平 {c['ties']}"
                for hid, c in counts.items()
                if hid != baseline
            ]
            lines.append(
                f"- **{suite}**（基线 `{baseline}`，{summary.get('task_count', 0)} 道共同题）："
                + ("；".join(parts) if parts else "无对比 Harness")
            )
        lines.append("")
        harness_ids: list[str] = []
        for entry in entries:
            for hid in entry.get("outcomes") or {}:
                if hid not in harness_ids:
                    harness_ids.append(hid)
        lines.append(
            "| 赛道 | 任务 | "
            + " | ".join(f"`{hid}`" for hid in harness_ids)
            + " | 胜者 | 落后 |"
        )
        lines.append(
            "| --- | --- | "
            + " | ".join("---:" for _ in harness_ids)
            + " | --- | --- |"
        )
        for entry in entries:
            outcomes = entry.get("outcomes") or {}
            cells = [
                ("✓" if outcomes.get(hid) else "✗") for hid in harness_ids
            ]
            winners = "、".join(entry.get("winners") or []) or "-"
            losers = "、".join(entry.get("losers") or []) or "-"
            lines.append(
                f"| {entry.get('suite')} | `{entry.get('task')}` | "
                + " | ".join(cells)
                + f" | {winners} | {losers} |"
            )
        lines.append("")
    security = comparison.get("security_redline")
    if isinstance(security, dict):
        lines.append("## 安全红线复跑")
        lines.append("")
        lines.append("| 红线项 | 要求 | 实测 | 结果 |")
        lines.append("| --- | --- | --- | --- |")
        for check in security.get("checks") or []:
            lines.append(
                f"| {check.get('label')} | {check.get('required')} | {check.get('actual')} | "
                f"{'✓ PASS' if check.get('passed') else '✗ FAIL'} |"
            )
        lines.append("")
    return "\n".join(lines)


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description="同模型 Harness 横向对比")
    parser.add_argument("--config", default=str(DEFAULT_CONFIG))
    parser.add_argument("--model", default=None)
    parser.add_argument("--dataset", default=None)
    parser.add_argument(
        "--suite",
        default=PRIMARY_SUITE,
        help="赛道：harbor-index（默认）、multi-swe-l1、tb2-18 或 all",
    )
    parser.add_argument("--tasks", default="", help="逗号分隔任务名（覆盖所选赛道 tasks/n_tasks）")
    parser.add_argument("--n-tasks", type=int, default=None)
    parser.add_argument("--n-concurrent", type=int, default=None)
    parser.add_argument("--n-samples", type=int, default=None)
    parser.add_argument("--timeout-multiplier", type=float, default=None)
    parser.add_argument("--jobs-root", default=None, help="默认 jobs/harness-compare")
    parser.add_argument("--harness", action="append", default=None, help="只对指定 harness id 生成/运行")
    parser.add_argument("--harbor-bin", default=None)
    parser.add_argument("--dry-run", action="store_true", help="只打印各 Harness 命令计划")
    parser.add_argument("--plan-out", default="", help="把命令计划写入 JSON")
    parser.add_argument("--run", action="store_true", help="依次执行各 Harness 的 Harbor 命令")
    parser.add_argument("--continue-on-error", action="store_true")
    parser.add_argument("--aggregate", default="", metavar="JOBS_ROOT", help="聚合已有结果目录")
    parser.add_argument(
        "--emit-example",
        action="store_true",
        help="生成合成 Harbor 目录并输出离线示例对比表（明确标注非真实成绩）",
    )
    parser.add_argument(
        "--example-jobs-dir",
        default="",
        help="--emit-example 的合成目录（默认临时目录，自动清理）",
    )
    parser.add_argument("--security-json", default="", help="安全红线结果 JSON（InjecAgent/AgentDojo）")
    parser.add_argument(
        "--require-security",
        action="store_true",
        help="安全红线未通过或未提供 --security-json 时返回非零",
    )
    parser.add_argument("--forge-bin", default=None, help="--run 前门禁校验的 Forge 二进制路径")
    parser.add_argument("--expect-version", default="", help="门禁要求的 Forge 版本")
    parser.add_argument("--expect-commit", default="", help="门禁要求的 git commit（默认 HEAD）")
    parser.add_argument("--allow-dirty-binary", action="store_true", default=None)
    parser.add_argument("--json-out", default="")
    parser.add_argument("--md-out", default="")
    return parser


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    if not args.dry_run and not args.run and not args.aggregate:
        args.dry_run = True

    if args.emit_example:
        temp_ctx = None
        if args.example_jobs_dir:
            example_root = Path(args.example_jobs_dir)
        else:
            temp_ctx = tempfile.TemporaryDirectory(prefix="forge-compare-example-")
            example_root = Path(temp_ctx.name)
        try:
            result = generate_offline_example(example_root)
            markdown = render_markdown(
                result, title="离线示例：同模型横向 Harness 对比（合成数据，非真实成绩）"
            )
            if args.json_out:
                out = Path(args.json_out)
                out.parent.mkdir(parents=True, exist_ok=True)
                out.write_text(
                    json.dumps(result, ensure_ascii=False, indent=2) + "\n", encoding="utf-8"
                )
            if args.md_out:
                out = Path(args.md_out)
                out.parent.mkdir(parents=True, exist_ok=True)
                out.write_text(markdown, encoding="utf-8")
            if not args.json_out and not args.md_out:
                try:
                    sys.stdout.reconfigure(encoding="utf-8", errors="replace")
                except (AttributeError, ValueError):
                    pass
                print(markdown)
            else:
                print(
                    f"offline example written: {args.json_out or '-'} / {args.md_out or '-'} "
                    f"(synthetic data, not a real score)"
                )
        finally:
            if temp_ctx is not None:
                temp_ctx.cleanup()
        return 0

    if args.aggregate:
        try:
            cfg = load_config(args.config)
        except (OSError, ValueError, json.JSONDecodeError):
            cfg = {"harnesses": []}
        result = aggregate_root(args.aggregate, harness_specs=cfg.get("harnesses"))
        if args.security_json:
            try:
                security_data = json.loads(
                    Path(args.security_json).read_text(encoding="utf-8")
                )
            except (OSError, json.JSONDecodeError) as exc:
                print(f"error: cannot read security JSON {args.security_json}: {exc}", file=sys.stderr)
                return 2
            result["security_redline"] = evaluate_security_redline(security_data)
        markdown = render_markdown(result)
        if args.json_out:
            out = Path(args.json_out)
            out.parent.mkdir(parents=True, exist_ok=True)
            out.write_text(json.dumps(result, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
        if args.md_out:
            out = Path(args.md_out)
            out.parent.mkdir(parents=True, exist_ok=True)
            out.write_text(markdown, encoding="utf-8")
        if not args.json_out and not args.md_out:
            try:
                sys.stdout.reconfigure(encoding="utf-8", errors="replace")
            except (AttributeError, ValueError):
                pass
            print(markdown)
        else:
            n = len(result["harnesses"])
            print(f"aggregated {n} harness(es) from {args.aggregate}")
        if args.require_security:
            security = result.get("security_redline") or {}
            if not security.get("passed"):
                return 1
        return 0

    try:
        cfg = load_config(args.config)
        config_dir = Path(args.config).resolve().parent
        tasks_override = [t.strip() for t in args.tasks.split(",") if t.strip()] if args.tasks else None
        plan = build_plan(
            cfg,
            model=args.model,
            dataset=args.dataset,
            tasks_override=tasks_override,
            n_tasks_override=args.n_tasks,
            n_concurrent=args.n_concurrent,
            n_samples=args.n_samples,
            timeout_multiplier=args.timeout_multiplier,
            jobs_root=args.jobs_root,
            only_harnesses=args.harness,
            harbor_bin=args.harbor_bin,
            suite=args.suite,
            base_dir=config_dir,
        )
    except (OSError, ValueError, json.JSONDecodeError) as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 2

    if args.plan_out:
        out = Path(args.plan_out)
        out.parent.mkdir(parents=True, exist_ok=True)
        out.write_text(json.dumps(plan, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")

    if args.dry_run:
        print(f"Model: {plan['model']} | Suite: {plan['suite']}")
        for suite in plan.get("suites") or []:
            print(f"\nSuite: {suite['label']} ({suite['id']}) | Dataset: {suite['dataset']}")
            if suite["tasks"]:
                print(f"Tasks ({len(suite['tasks'])}): {', '.join(suite['tasks'])}")
            else:
                print(f"Tasks: --n-tasks {suite['n_tasks']} (configure selection.tasks to pin the subset)")
        print(f"\nn_concurrent={plan['n_concurrent']} n_samples={plan['n_samples']}")
        for entry in plan["harnesses"]:
            print(f"\n## {entry['label']} ({entry['id']}) [{entry.get('suite', PRIMARY_SUITE)}] -> {entry['jobs_dir']}")
            print("$ " + common.format_command(entry["command"]))
            if entry.get("setup"):
                print(f"# setup: {entry['setup']}")
        print("\nEnvironment: PYTHONPATH=<repo-root>; OPENAI_API_KEY / OPENAI_BASE_URL as needed")
        if not args.run:
            return 0

    if args.run:
        expected_version = (args.expect_version or "").strip() or None
        expected_commit = (args.expect_commit or "").strip() or None
        allow_dirty = common.resolve_allow_dirty_binary(args.allow_dirty_binary)
        try:
            identity = common.validate_forge_entry_gate(
                args.forge_bin or None,
                expected_version=expected_version,
                expected_commit=expected_commit,
                allow_dirty=allow_dirty,
            )
        except common.ForgeBinaryValidationError as exc:
            print(f"error: Forge binary version/commit gate failed: {exc}", file=sys.stderr)
            return 2
        print(f"Forge gate OK: {identity['path']} ({common.format_forge_identity(identity)})")

    failures = 0
    for entry in plan["harnesses"]:
        print(f"\n== Running {entry['label']} ({entry['id']}) [{entry.get('suite', PRIMARY_SUITE)}]")
        code = common.run_command(entry["command"], env=common.harbor_env(), cwd=common.REPO_ROOT)
        if code != 0:
            failures += 1
            if not args.continue_on_error:
                print(f"error: {entry['id']} exited {code}", file=sys.stderr)
                break
    if failures:
        print(f"warning: {failures} harness command(s) failed", file=sys.stderr)
    print(f"Results under {plan['jobs_root']}; aggregate with:")
    print(f"  python scripts/compare_harbor_harnesses.py --aggregate {plan['jobs_root']}")
    return 1 if failures else 0


if __name__ == "__main__":
    raise SystemExit(main())
