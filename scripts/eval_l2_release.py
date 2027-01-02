#!/usr/bin/env python3
"""L2 发版基线：全量 terminal-bench@2.0（89 题）官方合规评测。

固定 ``max_turns=128``、``thinking=medium``、默认超时倍率 ``1.0x`` 与 ATIF
``trajectory.json`` 导出，用于版本发布前产出正式 Pass@1、AgentTimeoutError、
Token/费用与真 ATIF 合规成绩单。运行结束后默认调用
``scripts/classify_harbor_failures.py`` 生成失败聚类报告，并写出
``docs/eval-baselines/terminal-bench-2.0-<tag>.{json,md}``（默认 tag 为
``v1.3.0``）。

合规目标（对照 v1.0.0 基线 62/89 = 69.7%、AgentTimeout 未计分、$21.58）：

* Pass@1 ≥ 75.0%
* AgentTimeoutError 占比 < 5.0%
* 全量费用 ≤ $10.0 且较 v1.0.0 降幅 ≥ 50%
* 100% 完整 trial 具备真 ATIF（结构化 ``tool_calls``/``observation``，无
  ``forge-log-*`` 假步骤）
* 覆盖完整 89 题

无 Docker/API Key 时可离线使用 ``--dry-run``、``--emit-template`` 与
``--analyze-dir <job_dir>``。

示例::

    python scripts/eval_l2_release.py --dry-run --model openai/<model>
    python scripts/eval_l2_release.py --dry-run --emit-template
    python scripts/eval_l2_release.py --analyze-dir jobs/<job> --tag v1.3.0
    python scripts/eval_l2_release.py --model openai/<model> --tag v1.3.0
"""

from __future__ import annotations

import argparse
import json
import os
import statistics
import sys
import time
from datetime import datetime, timezone
from pathlib import Path
from typing import Any

SCRIPTS_DIR = Path(__file__).resolve().parent
if str(SCRIPTS_DIR) not in sys.path:
    sys.path.insert(0, str(SCRIPTS_DIR))

import harbor_eval_common as common  # noqa: E402
import classify_harbor_failures as classify  # noqa: E402
from eval_l1_errorset import run_classifier  # noqa: E402

DEFAULT_RELEASE_TAG = os.environ.get("FORGE_RELEASE_TAG", "v1.3.0")

# v1.0.0 official baseline reference numbers (fallback when JSON absent).
V100_PASS_AT_1 = 69.7
V100_TOTAL_COST_USD = 21.58

# M1-1 compliance thresholds.
TARGET_PASS_AT_1 = 75.0
TARGET_MAX_AGENT_TIMEOUT_RATE = 5.0
TARGET_MAX_TOTAL_COST_USD = 10.0
TARGET_COST_REDUCTION_RATIO = 0.5
TARGET_ATIF_VALID_RATE = 100.0
TARGET_TASK_COUNT = 89


def expected_task_count(baseline_path: Path | str = common.DEFAULT_BASELINE) -> int | None:
    try:
        data = json.loads(Path(baseline_path).read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError):
        return None
    tasks = data.get("tasks")
    if isinstance(tasks, list):
        return len(tasks)
    summary = data.get("summary")
    if isinstance(summary, dict) and isinstance(summary.get("tasks"), int):
        return summary["tasks"]
    return None


def v100_reference() -> dict[str, float]:
    """Load v1.0.0 reference pass@1 / cost from the baseline JSON when present."""
    pass_at_1 = V100_PASS_AT_1
    total_cost = V100_TOTAL_COST_USD
    try:
        data = json.loads(common.DEFAULT_BASELINE.read_text(encoding="utf-8"))
        summary = data.get("summary")
        if isinstance(summary, dict):
            if isinstance(summary.get("overall_pass_rate"), (int, float)):
                pass_at_1 = float(summary["overall_pass_rate"])
            if isinstance(summary.get("cost_usd"), (int, float)):
                total_cost = float(summary["cost_usd"])
    except (OSError, json.JSONDecodeError, TypeError):
        pass
    return {"pass_at_1": pass_at_1, "total_cost_usd": total_cost}


def build_l2_command(
    *,
    model: str,
    dataset: str = common.DEFAULT_DATASET,
    max_turns: int = 128,
    thinking: str = "medium",
    tool_profile: str | None = "headless",
    verify: str | None = None,
    sandbox: bool = False,
    run_code: bool = False,
    defer_tools: bool = False,
    agent_timeout_sec: int | float | str | None = None,
    timeout_multiplier: float = 1.0,
    agent_timeout_multiplier: float | None = None,
    verifier_timeout_multiplier: float | None = None,
    n_concurrent: int = 4,
    n_samples: int = 1,
    jobs_dir: str = "jobs",
    job_name: str | None = None,
    harbor_bin: str | None = None,
    binary_path: str | None = None,
    expected_version: str | None = None,
    expected_commit: str | None = None,
    allow_dirty_binary: bool = False,
) -> list[str]:
    return common.build_harbor_run_command(
        model=model,
        dataset=dataset,
        agent=common.FORGE_AGENT,
        agent_kwargs=common.forge_agent_kwargs(
            max_turns=max_turns,
            thinking=thinking,
            tool_profile=tool_profile,
            verify=verify,
            sandbox=sandbox,
            run_code=run_code,
            defer_tools=defer_tools,
            agent_timeout_sec=agent_timeout_sec,
            binary_path=binary_path,
            expected_version=expected_version,
            expected_commit=expected_commit,
            allow_dirty_binary=allow_dirty_binary,
        ),
        n_concurrent=n_concurrent,
        n_samples=n_samples,
        timeout_multiplier=timeout_multiplier,
        agent_timeout_multiplier=agent_timeout_multiplier,
        verifier_timeout_multiplier=verifier_timeout_multiplier,
        jobs_dir=jobs_dir,
        job_name=job_name,
        harbor_bin=harbor_bin,
    )


# ---------------------------------------------------------------------------
# True ATIF validation + L2 metrics
# ---------------------------------------------------------------------------


def validate_atif_trajectory(path: Path | str) -> dict[str, Any]:
    """Validate one trial's ATIF ``agent/trajectory.json`` for true tool trace.

    A trajectory is valid when it is parseable ATIF JSON with non-empty
    ``steps`` and ``final_metrics``, every ``tool_calls`` entry carries a
    structured ``tool_call_id``/``function_name``/``arguments`` object, and no
    legacy ``forge-log-*`` synthesized call ids are present.
    """
    trajectory_path = Path(path)
    result: dict[str, Any] = {
        "path": str(trajectory_path),
        "exists": trajectory_path.is_file(),
        "valid": False,
        "errors": [],
        "steps": 0,
        "tool_calls": 0,
        "tool_errors": 0,
        "synthetic_calls": 0,
        "schema_version": "",
    }
    if not trajectory_path.is_file():
        result["errors"].append("trajectory.json missing")
        return result
    try:
        data = json.loads(trajectory_path.read_text(encoding="utf-8"))
    except (OSError, UnicodeDecodeError, json.JSONDecodeError) as exc:
        result["errors"].append(f"unreadable trajectory JSON: {exc}")
        return result
    if not isinstance(data, dict):
        result["errors"].append("trajectory root is not an object")
        return result

    schema = data.get("schema_version")
    if isinstance(schema, str) and schema:
        result["schema_version"] = schema
        if not schema.upper().startswith("ATIF"):
            result["errors"].append(f"unexpected schema_version: {schema!r}")
    else:
        result["errors"].append("missing schema_version")

    steps = data.get("steps")
    if not isinstance(steps, list) or not steps:
        result["errors"].append("steps missing or empty")
        steps = []
    result["steps"] = len(steps)

    final_metrics = data.get("final_metrics")
    if not isinstance(final_metrics, dict):
        result["errors"].append("final_metrics missing or not an object")

    for idx, step in enumerate(steps):
        if not isinstance(step, dict):
            result["errors"].append(f"steps[{idx}] is not an object")
            continue
        calls = step.get("tool_calls")
        if calls is None:
            continue
        if not isinstance(calls, list):
            result["errors"].append(f"steps[{idx}].tool_calls is not a list")
            continue
        for cidx, call in enumerate(calls):
            result["tool_calls"] += 1
            if not isinstance(call, dict):
                result["errors"].append(f"steps[{idx}].tool_calls[{cidx}] is not an object")
                continue
            call_id = call.get("tool_call_id")
            name = call.get("function_name")
            args = call.get("arguments")
            if not isinstance(call_id, str) or not call_id.strip():
                result["errors"].append(
                    f"steps[{idx}].tool_calls[{cidx}] missing tool_call_id"
                )
            elif call_id.startswith("forge-log-"):
                result["synthetic_calls"] += 1
            if not isinstance(name, str) or not name.strip():
                result["errors"].append(
                    f"steps[{idx}].tool_calls[{cidx}] missing function_name"
                )
            if not isinstance(args, dict):
                result["errors"].append(
                    f"steps[{idx}].tool_calls[{cidx}] arguments must be an object"
                )
        observation = step.get("observation")
        if observation is None:
            continue
        if not isinstance(observation, dict):
            result["errors"].append(f"steps[{idx}].observation is not an object")
            continue
        results = observation.get("results")
        if results is None:
            continue
        if not isinstance(results, list):
            result["errors"].append(f"steps[{idx}].observation.results is not a list")
            continue
        for ridx, item in enumerate(results):
            if not isinstance(item, dict):
                result["errors"].append(
                    f"steps[{idx}].observation.results[{ridx}] is not an object"
                )
                continue
            extra = item.get("extra")
            if isinstance(extra, dict) and (
                extra.get("is_error") is True or extra.get("error_code")
            ):
                result["tool_errors"] += 1

    if result["synthetic_calls"]:
        result["errors"].append(
            f"{result['synthetic_calls']} synthetic forge-log-* tool call(s) present"
        )
    if result["tool_calls"] == 0:
        result["errors"].append("no tool_calls recorded (empty trajectory)")
    result["valid"] = not result["errors"]
    return result


def _trial_children(job_dir: Path) -> list[Path]:
    try:
        children = sorted(job_dir.iterdir())
    except OSError:
        return []
    return [
        child
        for child in children
        if child.is_dir() and not child.name.startswith(".")
    ]


def collect_l2_trials(job_dir: Path | str) -> dict[str, Any]:
    """Read all complete trials under one Harbor job directory, including ATIF checks."""
    root = Path(job_dir)
    trials: list[dict[str, Any]] = []
    incomplete = 0
    for trial_dir in _trial_children(root):
        if not (trial_dir / "result.json").is_file():
            if (trial_dir / "exception.txt").is_file() or (trial_dir / "agent").is_dir():
                incomplete += 1
            continue
        record = classify.classify_record(classify.extract_trial(trial_dir, root))
        atif = validate_atif_trajectory(trial_dir / "agent" / "trajectory.json")
        trials.append(
            {
                "task": record["task"],
                "trial": record["trial"],
                "category": record["category"],
                "status": "PASS" if record["category"] == "passed" else "FAIL",
                "reward": record.get("reward"),
                "exception_type": record.get("exception_type") or "",
                "reason": record.get("reason") or "",
                "input_tokens": record["input_tokens"],
                "output_tokens": record["output_tokens"],
                "cache_tokens": record["cache_tokens"],
                "cost_usd": record["cost_usd"],
                "duration_sec": record.get("duration_sec"),
                "tool_calls_logged": record.get("tool_calls_logged", 0),
                "atif_valid": bool(atif["valid"]),
                "atif_tool_calls": atif["tool_calls"],
                "atif_errors": atif["errors"],
            }
        )
    return {"trials": trials, "incomplete": incomplete}


def compute_l2_summary(trials: list[dict[str, Any]], incomplete: int = 0) -> dict[str, Any]:
    tasks = len(trials)
    passed = sum(1 for t in trials if t.get("status") == "PASS")
    scored = sum(1 for t in trials if t.get("reward") is not None)
    agent_timeout = sum(
        1 for t in trials if str(t.get("exception_type") or "") == "AgentTimeoutError"
    )
    verifier_timeout = sum(
        1 for t in trials if str(t.get("exception_type") or "") == "VerifierTimeoutError"
    )
    atif_valid = sum(1 for t in trials if t.get("atif_valid"))
    costs = [float(t.get("cost_usd") or 0.0) for t in trials]
    total_cost = sum(costs)
    categories: dict[str, int] = {}
    for trial in trials:
        cat = str(trial.get("category") or "other")
        categories[cat] = categories.get(cat, 0) + 1
    return {
        "tasks": tasks,
        "passed": passed,
        "failed": tasks - passed,
        "scored": scored,
        "overall_pass_rate": round(100.0 * passed / tasks, 1) if tasks else 0.0,
        "scored_pass_rate": round(100.0 * passed / scored, 1) if scored else 0.0,
        "agent_timeout_errors": agent_timeout,
        "agent_timeout_rate": round(100.0 * agent_timeout / tasks, 1) if tasks else 0.0,
        "verifier_timeout_errors": verifier_timeout,
        "input_tokens": sum(int(t.get("input_tokens") or 0) for t in trials),
        "output_tokens": sum(int(t.get("output_tokens") or 0) for t in trials),
        "cache_tokens": sum(int(t.get("cache_tokens") or 0) for t in trials),
        "cost_usd": round(total_cost, 4),
        "mean_cost_per_task_usd": round(total_cost / tasks, 4) if tasks else 0.0,
        "median_cost_per_task_usd": round(statistics.median(costs), 4) if costs else 0.0,
        "atif_total": tasks,
        "atif_valid": atif_valid,
        "atif_valid_rate": round(100.0 * atif_valid / tasks, 1) if tasks else 0.0,
        "atif_tool_calls": sum(int(t.get("atif_tool_calls") or 0) for t in trials),
        "incomplete_trials": incomplete,
        "categories": categories,
    }


def evaluate_l2_compliance(
    summary: dict[str, Any],
    *,
    reference: dict[str, float] | None = None,
    expected_tasks: int = TARGET_TASK_COUNT,
) -> dict[str, Any]:
    """Evaluate the M1-1 official compliance gates against a summary."""
    ref = reference or v100_reference()
    tasks = int(summary.get("tasks") or 0)
    pass_at_1 = float(summary.get("overall_pass_rate") or 0.0)
    timeout_rate = float(summary.get("agent_timeout_rate") or 0.0)
    total_cost = float(summary.get("cost_usd") or 0.0)
    atif_rate = float(summary.get("atif_valid_rate") or 0.0)
    atif_valid = int(summary.get("atif_valid") or 0)
    max_cost_allowed = min(
        TARGET_MAX_TOTAL_COST_USD,
        float(ref.get("total_cost_usd", V100_TOTAL_COST_USD)) * TARGET_COST_REDUCTION_RATIO,
    )
    checks = [
        {
            "id": "pass_at_1",
            "label": "Pass@1 ≥ 75.0%",
            "passed": tasks > 0 and pass_at_1 >= TARGET_PASS_AT_1,
            "actual": pass_at_1,
            "threshold": TARGET_PASS_AT_1,
            "detail": f"较 v1.0.0 {ref.get('pass_at_1', V100_PASS_AT_1)}% "
            f"({pass_at_1 - float(ref.get('pass_at_1', V100_PASS_AT_1)):+.1f}pp)",
        },
        {
            "id": "agent_timeout_rate",
            "label": "AgentTimeoutError < 5.0%",
            "passed": tasks > 0 and timeout_rate < TARGET_MAX_AGENT_TIMEOUT_RATE,
            "actual": timeout_rate,
            "threshold": TARGET_MAX_AGENT_TIMEOUT_RATE,
            "detail": f"{summary.get('agent_timeout_errors', 0)}/{tasks} trials",
        },
        {
            "id": "cost_budget",
            "label": "总费用 ≤ $10 且较 v1.0.0 降 ≥ 50%",
            "passed": tasks > 0 and total_cost <= max_cost_allowed,
            "actual": total_cost,
            "threshold": round(max_cost_allowed, 4),
            "detail": f"v1.0.0 ${ref.get('total_cost_usd', V100_TOTAL_COST_USD):.2f} → "
            f"${total_cost:.2f}",
        },
        {
            "id": "true_atif",
            "label": "100% 完整 trial 为真 ATIF 轨迹",
            "passed": tasks > 0 and atif_rate >= TARGET_ATIF_VALID_RATE and atif_valid == tasks,
            "actual": atif_rate,
            "threshold": TARGET_ATIF_VALID_RATE,
            "detail": f"{atif_valid}/{tasks} valid trajectories",
        },
        {
            "id": "full_tasks",
            "label": f"覆盖全量 {expected_tasks} 题",
            "passed": tasks == expected_tasks,
            "actual": tasks,
            "threshold": expected_tasks,
            "detail": f"incomplete trial dirs: {summary.get('incomplete_trials', 0)}",
        },
    ]
    return {
        "compliant": all(c["passed"] for c in checks),
        "checks": checks,
        "reference": {
            "v100_pass_at_1": ref.get("pass_at_1", V100_PASS_AT_1),
            "v100_total_cost_usd": ref.get("total_cost_usd", V100_TOTAL_COST_USD),
        },
    }


def build_l2_baseline(
    *,
    tag: str,
    trials: list[dict[str, Any]],
    incomplete: int,
    agent_kwargs: dict[str, Any],
    command: list[str] | None = None,
    forge_commit: str = "",
    model: str = "",
    measured_at: str | None = None,
    template: bool = False,
) -> dict[str, Any]:
    summary = compute_l2_summary(trials, incomplete)
    compliance = evaluate_l2_compliance(summary)
    if template:
        summary = compute_l2_summary([], 0)
        compliance = {
            "compliant": False,
            "pending": True,
            "checks": [
                {
                    **check,
                    "passed": False,
                    "pending": True,
                    "actual": None,
                    "detail": "待真实 L2-89 运行",
                }
                for check in compliance["checks"]
            ],
            "reference": compliance["reference"],
        }
    return {
        "schema_version": 2,
        "status": "template" if template else "measured",
        "dataset": common.DEFAULT_DATASET,
        "forge_version": tag,
        "forge_commit": forge_commit,
        "model": model,
        "measured_at": measured_at
        or datetime.now(timezone.utc).strftime("%Y-%m-%d"),
        "agent": common.FORGE_AGENT,
        "agent_kwargs": agent_kwargs,
        "command": command or [],
        "summary": summary,
        "compliance": compliance,
        "tasks": [
            {
                "task": t["task"],
                "trial": t["trial"],
                "status": t["status"],
                "reward": t.get("reward"),
                "category": t.get("category"),
                "exception": t.get("exception_type") or None,
                "atif_valid": t.get("atif_valid"),
                "atif_tool_calls": t.get("atif_tool_calls", 0),
                "input_tokens": t.get("input_tokens", 0),
                "output_tokens": t.get("output_tokens", 0),
                "cache_tokens": t.get("cache_tokens", 0),
                "cost_usd": t.get("cost_usd", 0.0),
                "duration_sec": t.get("duration_sec"),
            }
            for t in trials
        ],
    }


def render_l2_markdown(baseline: dict[str, Any]) -> str:
    summary = baseline.get("summary") or {}
    compliance = baseline.get("compliance") or {}
    tasks = baseline.get("tasks") or []
    template = baseline.get("status") == "template"
    lines: list[str] = []
    title = f"# Terminal-Bench 2.0 外部基准评测报告（Forge {baseline.get('forge_version', '?')}，L2-89）"
    lines.append(title)
    lines.append("")
    if template:
        lines.append("> **模板 / 待实测（非真实成绩）**：本文件由 `scripts/eval_l2_release.py --dry-run --emit-template` 生成，")
        lines.append("> 尚未运行真实模型 L2-89，不含任何分数；真实运行会覆盖本文件为 `status: measured`。")
        lines.append("")
    lines.append("## 结论先行")
    lines.append("")
    if template:
        lines.append("- **Pass@1**：待实测（目标 ≥ 75.0%，v1.0.0 基线 69.7%）")
        lines.append("- **AgentTimeoutError**：待实测（目标 < 5.0%）")
        lines.append("- **总费用**：待实测（目标 ≤ $10.0 且较 v1.0.0 $21.58 降 ≥ 50%）")
        lines.append("- **真 ATIF 轨迹**：待实测（目标 100% 完整 trial 通过结构化 ATIF 校验）")
    else:
        lines.append(
            f"- **全量通过率（Pass@1）**：**{summary.get('passed', 0)} / {summary.get('tasks', 0)}"
            f"（{summary.get('overall_pass_rate', 0.0)}%）**；有效计分通过率 "
            f"{summary.get('passed', 0)} / {summary.get('scored', 0)}（{summary.get('scored_pass_rate', 0.0)}%）"
        )
        lines.append(
            f"- **AgentTimeoutError**：{summary.get('agent_timeout_errors', 0)} / "
            f"{summary.get('tasks', 0)}（{summary.get('agent_timeout_rate', 0.0)}%，目标 < 5.0%）"
        )
        lines.append(
            f"- **Token 与成本**：{summary.get('input_tokens', 0):,} input / "
            f"{summary.get('output_tokens', 0):,} output / {summary.get('cache_tokens', 0):,} cache；"
            f"总费用 **${summary.get('cost_usd', 0.0):.4f}**（均值 ${summary.get('mean_cost_per_task_usd', 0.0):.4f}/题）"
        )
        lines.append(
            f"- **真 ATIF 轨迹**：{summary.get('atif_valid', 0)} / {summary.get('tasks', 0)}"
            f"（{summary.get('atif_valid_rate', 0.0)}%，工具调用 {summary.get('atif_tool_calls', 0):,} 次）"
        )
    lines.append("")
    lines.append("## 合规验收")
    lines.append("")
    lines.append("| 验收项 | 状态 | 实测 | 门槛 | 说明 |")
    lines.append("| --- | --- | ---: | ---: | --- |")
    for check in compliance.get("checks") or []:
        status = "待实测" if check.get("pending") else ("PASS" if check.get("passed") else "FAIL")
        actual = check.get("actual")
        threshold = check.get("threshold")
        actual_text = f"{actual}" if isinstance(actual, (int, float)) else "-"
        threshold_text = f"{threshold}" if isinstance(threshold, (int, float)) else "-"
        lines.append(
            f"| {check.get('label')} | {status} | {actual_text} | {threshold_text} | "
            f"{check.get('detail', '')} |"
        )
    lines.append("")
    lines.append("## 环境与评测配置")
    lines.append("")
    lines.append(f"- 数据集：`{baseline.get('dataset')}`（全量 89 题）")
    lines.append(f"- Forge 版本：`{baseline.get('forge_version')}`（commit `{baseline.get('forge_commit') or '未记录'}`）")
    lines.append(f"- 模型：`{baseline.get('model') or '未记录'}`")
    lines.append(f"- 适配器：`{baseline.get('agent')}`")
    lines.append(f"- Agent 参数：`{json.dumps(baseline.get('agent_kwargs') or {}, ensure_ascii=False)}`")
    lines.append(f"- 评测日期：{baseline.get('measured_at', '未记录')}")
    lines.append("")
    lines.append("## 复现命令")
    lines.append("")
    command = baseline.get("command") or []
    lines.append("```bash")
    lines.append(common.format_command(command) if command else "python scripts/eval_l2_release.py --model openai/<model> --tag v1.3.0")
    lines.append("```")
    lines.append("")
    if not template and tasks:
        lines.append("## 失败与异常归因")
        lines.append("")
        categories = summary.get("categories") or {}
        for cat in sorted(categories):
            if cat == "passed":
                continue
            failed_tasks = [t["task"] for t in tasks if t.get("category") == cat]
            lines.append(f"- `{cat}`（{categories[cat]}）：" + "、".join(f"`{x}`" for x in failed_tasks))
        lines.append("")
        lines.append("## 逐题明细")
        lines.append("")
        lines.append("| 任务 | 状态 | 异常 | ATIF | Input | Output | Cache | 费用 | 耗时(s) |")
        lines.append("| --- | --- | --- | --- | ---: | ---: | ---: | ---: | ---: |")
        for t in sorted(tasks, key=lambda item: item.get("task") or ""):
            duration = t.get("duration_sec")
            dur_text = f"{float(duration):.0f}" if isinstance(duration, (int, float)) else "-"
            lines.append(
                f"| `{t.get('task')}` | {t.get('status')} | {t.get('exception') or '-'} | "
                f"{'✓' if t.get('atif_valid') else '✗'} | {int(t.get('input_tokens') or 0):,} | "
                f"{int(t.get('output_tokens') or 0):,} | {int(t.get('cache_tokens') or 0):,} | "
                f"${float(t.get('cost_usd') or 0.0):.4f} | {dur_text} |"
            )
        lines.append("")
    lines.append("> 合规与真 ATIF 校验由 `scripts/eval_l2_release.py` 自动计算；失败聚类可另行运行 "
                 "`scripts/classify_harbor_failures.py`。")
    lines.append("")
    return "\n".join(lines)


def _write_outputs(
    baseline: dict[str, Any],
    json_path: Path | None,
    md_path: Path | None,
) -> None:
    if json_path is not None:
        json_path.parent.mkdir(parents=True, exist_ok=True)
        json_path.write_text(json.dumps(baseline, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    if md_path is not None:
        md_path.parent.mkdir(parents=True, exist_ok=True)
        md_path.write_text(render_l2_markdown(baseline) + "\n", encoding="utf-8")


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description="L2 发版全量评测（terminal-bench@2.0，89 题）")
    parser.add_argument("--model", default=os.environ.get("FORGE_MODEL", ""))
    parser.add_argument("--dataset", default=common.DEFAULT_DATASET)
    parser.add_argument(
        "--tag",
        default=DEFAULT_RELEASE_TAG,
        help="版本标签，例如 v1.3.0，用于报告文件名与 job 名",
    )
    parser.add_argument("--max-turns", type=int, default=128)
    parser.add_argument("--thinking", default="medium")
    parser.add_argument(
        "--tool-profile",
        default="headless",
        choices=("full", "coding", "headless", "desktop"),
        help="Forge 工具档位（默认 headless）",
    )
    parser.add_argument(
        "--verify",
        default="",
        choices=("", "off", "auto", "always"),
        help="独立上下文 Verifier Pass（off/auto/always，留空沿用 Forge 默认 auto）",
    )
    parser.add_argument(
        "--agent-timeout-sec",
        default=None,
        help="回退墙钟超时（秒）；优先使用 Harbor 任务自带 timeout_sec",
    )
    parser.add_argument("--sandbox", action="store_true")
    parser.add_argument("--run-code", action="store_true")
    parser.add_argument("--defer-tools", action="store_true")
    parser.add_argument("--timeout-multiplier", type=float, default=1.0)
    parser.add_argument("--agent-timeout-multiplier", type=float, default=1.0)
    parser.add_argument("--verifier-timeout-multiplier", type=float, default=None)
    parser.add_argument("--n-concurrent", "-n", type=int, default=4)
    parser.add_argument("--n-samples", "-k", type=int, default=1)
    parser.add_argument("--jobs-dir", default="jobs")
    parser.add_argument("--job-name", default="")
    parser.add_argument("--harbor-bin", default=None)
    parser.add_argument(
        "--forge-bin",
        default="",
        help="待测 Linux Forge 二进制（默认 bin/forge-linux-<arch> 或 FORGE_LINUX_BIN）",
    )
    parser.add_argument(
        "--expect-version",
        default=os.environ.get("FORGE_EXPECTED_VERSION", ""),
        help="期望的 forge --version 版本号（留空仅校验语义格式）",
    )
    parser.add_argument(
        "--expect-commit",
        default=os.environ.get("FORGE_EXPECTED_COMMIT", ""),
        help="期望的 git commit（默认校验为仓库 HEAD）",
    )
    parser.add_argument(
        "--allow-dirty-binary",
        dest="allow_dirty_binary",
        action="store_true",
        default=None,
        help="显式允许 vcs.modified=true 的二进制（默认读取 FORGE_ALLOW_DIRTY_BINARY）",
    )
    parser.add_argument(
        "--no-allow-dirty-binary",
        dest="allow_dirty_binary",
        action="store_false",
        help="显式拒绝脏二进制（覆盖 FORGE_ALLOW_DIRTY_BINARY=1）",
    )
    parser.add_argument("--dry-run", action="store_true")
    parser.add_argument(
        "--emit-template",
        action="store_true",
        help="与 --dry-run 同用：写出不含任何分数的 v1.3.0 基线模板文件",
    )
    parser.add_argument(
        "--analyze-dir",
        default="",
        help="离线分析已有 Harbor job 目录并生成 L2 基线/合规报告（不运行 Harbor）",
    )
    parser.add_argument("--baseline-json-out", default="", help="L2 基线 JSON 输出路径")
    parser.add_argument("--baseline-md-out", default="", help="L2 基线 Markdown 输出路径")
    parser.add_argument("--no-baseline", action="store_true", help="真实运行后不生成 L2 基线文件")
    parser.add_argument(
        "--require-compliance",
        action="store_true",
        help="合规未达标时以退出码 1 结束（需配合 --analyze-dir 或真实运行）",
    )
    parser.add_argument("--json-out", default="", help="失败聚类 JSON 输出路径")
    parser.add_argument("--md-out", default="", help="失败聚类 Markdown 输出路径")
    parser.add_argument("--no-classify", action="store_true")
    return parser


def _default_baseline_paths(tag: str) -> tuple[Path, Path]:
    base = common.REPO_ROOT / "docs" / "eval-baselines"
    return base / f"terminal-bench-2.0-{tag}.json", base / f"terminal-bench-2.0-{tag}.md"


def _resolve_baseline_paths(args: argparse.Namespace) -> tuple[Path, Path]:
    default_json, default_md = _default_baseline_paths(args.tag)
    json_path = Path(args.baseline_json_out) if args.baseline_json_out else default_json
    md_path = Path(args.baseline_md_out) if args.baseline_md_out else default_md
    return json_path, md_path


def _agent_kwargs_for_baseline(args: argparse.Namespace) -> dict[str, Any]:
    return {
        "max_turns": args.max_turns,
        "thinking": args.thinking,
        "tool_profile": args.tool_profile,
        "verify": args.verify or None,
        "sandbox": args.sandbox,
        "run_code": args.run_code,
        "defer_tools": args.defer_tools,
    }


def analyze_job_dir(
    job_dir: Path | str,
    *,
    tag: str,
    agent_kwargs: dict[str, Any] | None = None,
    command: list[str] | None = None,
    forge_commit: str = "",
    model: str = "",
) -> dict[str, Any]:
    collected = collect_l2_trials(job_dir)
    return build_l2_baseline(
        tag=tag,
        trials=collected["trials"],
        incomplete=collected["incomplete"],
        agent_kwargs=agent_kwargs or {},
        command=command,
        forge_commit=forge_commit,
        model=model,
    )


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    if not args.model and not args.dry_run and not args.analyze_dir:
        print("error: --model (or FORGE_MODEL) is required", file=sys.stderr)
        return 2

    json_path, md_path = _resolve_baseline_paths(args)

    if args.analyze_dir:
        baseline = analyze_job_dir(
            args.analyze_dir,
            tag=args.tag,
            agent_kwargs=_agent_kwargs_for_baseline(args),
            forge_commit=(args.expect_commit or "").strip(),
            model=args.model,
        )
        _write_outputs(baseline, json_path, md_path)
        print(render_l2_markdown(baseline))
        print(f"L2 baseline written: {json_path} / {md_path}")
        if args.require_compliance and not baseline["compliance"].get("compliant"):
            return 1
        return 0

    model = args.model or "openai/MODEL"
    job_name = args.job_name or (f"release-{args.tag}" if args.tag else None)
    expected_version = (args.expect_version or "").strip() or None
    expected_commit = (args.expect_commit or "").strip() or None
    allow_dirty_binary = common.resolve_allow_dirty_binary(args.allow_dirty_binary)
    identity: dict[str, Any] | None = None
    if not args.dry_run:
        try:
            identity = common.validate_forge_entry_gate(
                args.forge_bin or None,
                expected_version=expected_version,
                expected_commit=expected_commit,
                allow_dirty=allow_dirty_binary,
            )
        except common.ForgeBinaryValidationError as exc:
            print(f"error: Forge binary version/commit gate failed: {exc}", file=sys.stderr)
            return 2
        expected_commit = identity["revision"]
        print(f"Forge gate OK: {identity['path']} ({common.format_forge_identity(identity)})")
    cmd = build_l2_command(
        model=model,
        dataset=args.dataset,
        max_turns=args.max_turns,
        thinking=args.thinking,
        tool_profile=args.tool_profile,
        verify=args.verify or None,
        sandbox=args.sandbox,
        run_code=args.run_code,
        defer_tools=args.defer_tools,
        agent_timeout_sec=args.agent_timeout_sec,
        timeout_multiplier=args.timeout_multiplier,
        agent_timeout_multiplier=args.agent_timeout_multiplier,
        verifier_timeout_multiplier=args.verifier_timeout_multiplier,
        n_concurrent=args.n_concurrent,
        n_samples=args.n_samples,
        jobs_dir=args.jobs_dir,
        job_name=job_name,
        harbor_bin=args.harbor_bin,
        binary_path=args.forge_bin or None,
        expected_version=expected_version,
        expected_commit=expected_commit,
        allow_dirty_binary=allow_dirty_binary,
    )
    expected = expected_task_count()
    if args.dry_run:
        if expected:
            print(f"Dataset: {args.dataset} (~{expected} tasks; full release baseline)")
        else:
            print(f"Dataset: {args.dataset} (full release baseline)")
        print(
            f"Policy: max_turns={args.max_turns}, thinking={args.thinking}, "
            f"timeout={args.timeout_multiplier:g}x, agent_timeout="
            f"{args.agent_timeout_multiplier if args.agent_timeout_multiplier is not None else 'inherit'}, ATIF=on"
        )
        ref = v100_reference()
        print(
            f"Compliance: Pass@1>={TARGET_PASS_AT_1:.1f}% (v1.0.0 {ref['pass_at_1']:.1f}%), "
            f"AgentTimeoutError<{TARGET_MAX_AGENT_TIMEOUT_RATE:.1f}%, "
            f"cost<=${TARGET_MAX_TOTAL_COST_USD:.2f} (<=50% of v1.0.0 ${ref['total_cost_usd']:.2f}), "
            f"true ATIF=100%, tasks={TARGET_TASK_COUNT}"
        )
        print(f"Baseline outputs: {json_path} / {md_path}")
        print("Environment: PYTHONPATH=<repo-root>; OPENAI_API_KEY / OPENAI_BASE_URL as needed")
        gate_bin = args.forge_bin or str(common.default_linux_forge_bin())
        print(
            f"Forge gate: {gate_bin} (--version + embedded vcs.revision vs HEAD, clean tree)"
        )
        print(common.format_command(cmd))
        if args.emit_template:
            template = build_l2_baseline(
                tag=args.tag,
                trials=[],
                incomplete=0,
                agent_kwargs=_agent_kwargs_for_baseline(args),
                command=cmd,
                forge_commit=expected_commit or "",
                model=model,
                template=True,
            )
            _write_outputs(template, json_path, md_path)
            print(f"L2 template written (no scores fabricated): {json_path} / {md_path}")
        return 0

    jobs_root = Path(args.jobs_dir)
    started = time.time()
    code = common.run_command(cmd, env=common.harbor_env(), cwd=common.REPO_ROOT)
    job_dir = common.latest_job_dir(jobs_root, since=started - 5)
    if not args.no_classify:
        if job_dir is not None:
            json_out = args.json_out or (
                f"eval-reports/l2-{args.tag}.json" if args.tag else None
            )
            md_out = args.md_out or (f"eval-reports/l2-{args.tag}.md" if args.tag else None)
            run_classifier(job_dir, json_out, md_out)
        else:
            print("warning: no new Harbor job directory found for classification", file=sys.stderr)

    compliance_ok = True
    if not args.no_baseline:
        if job_dir is not None:
            baseline = analyze_job_dir(
                job_dir,
                tag=args.tag,
                agent_kwargs=_agent_kwargs_for_baseline(args),
                command=cmd,
                forge_commit=expected_commit or "",
                model=model,
            )
            _write_outputs(baseline, json_path, md_path)
            compliance_ok = bool(baseline["compliance"].get("compliant"))
            print(f"L2 baseline written: {json_path} / {md_path}")
            print(
                "L2 compliance: "
                + ("PASS" if compliance_ok else "FAIL")
                + " ("
                + ", ".join(
                    f"{c['id']}={'ok' if c['passed'] else 'fail'}"
                    for c in baseline["compliance"].get("checks", [])
                )
                + ")"
            )
        else:
            compliance_ok = False
            print("warning: no new Harbor job directory found for L2 baseline", file=sys.stderr)
    if args.require_compliance and not compliance_ok:
        return 1
    return code


if __name__ == "__main__":
    raise SystemExit(main())
