#!/usr/bin/env python3
"""Multi-SWE L1-40 复测脚本：固定 40 题 + 空 patch 率统计（M1-2）。

读取 ``docs/eval-baselines/multi-swe-l1-subset.json`` 的 40 题固定切片，生成
Harbor ``harbor run --dataset multi-swe-flash --include-task-name ...`` 命令，
并在运行后/离线分析已有 job 目录时统计 Pass@1 与 **空 patch 率**（trajectory
或 ``forge.log`` 中没有任何写文件工具调用的 trial 视为空 patch）。

验收目标：空 patch 率 < 15.0%（``--require-target`` 时未达标返回 1）。

无 Docker/API Key 时可离线使用 ``--list``、``--dry-run`` 与
``--analyze-dir <job_dir>``。

示例::

    python scripts/eval_multi_swe_l1.py --list
    python scripts/eval_multi_swe_l1.py --dry-run --model openai/<model>
    python scripts/eval_multi_swe_l1.py --analyze-dir jobs/<job> \\
        --json-out eval-reports/multi-swe-l1.json --md-out eval-reports/multi-swe-l1.md
"""

from __future__ import annotations

import argparse
import json
import os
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

DEFAULT_SUBSET = common.REPO_ROOT / "docs" / "eval-baselines" / "multi-swe-l1-subset.json"
EXPECTED_L1_TASKS = 40
EMPTY_PATCH_TARGET_MAX_RATE = 15.0


def load_subset(path: Path | str = DEFAULT_SUBSET) -> dict[str, Any]:
    """Load and validate the fixed Multi-SWE L1-40 subset."""
    subset_path = Path(path)
    try:
        data = json.loads(subset_path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        raise ValueError(f"cannot read Multi-SWE subset {subset_path}: {exc}") from exc
    if not isinstance(data, dict):
        raise ValueError("Multi-SWE subset root must be an object")
    tasks = data.get("tasks")
    if not isinstance(tasks, list) or not tasks:
        raise ValueError("Multi-SWE subset has no tasks list")
    names: list[str] = []
    for entry in tasks:
        if not isinstance(entry, dict) or not str(entry.get("task") or "").strip():
            raise ValueError("each Multi-SWE task entry needs a task name")
        names.append(str(entry["task"]).strip())
    if len(names) != len(set(names)):
        raise ValueError("Multi-SWE subset contains duplicate task names")
    selection = data.get("selection") if isinstance(data.get("selection"), dict) else {}
    declared = selection.get("task_count")
    if declared is not None and int(declared) != len(tasks):
        raise ValueError(
            f"selection.task_count={declared} does not match {len(tasks)} tasks"
        )
    return {
        "path": str(subset_path),
        "dataset": str(data.get("dataset") or "multi-swe-flash"),
        "tasks": tasks,
        "task_names": names,
        "agent_kwargs": data.get("agent_kwargs") if isinstance(data.get("agent_kwargs"), dict) else {},
    }


def select_task_names(
    subset: dict[str, Any], requested: list[str] | None = None
) -> list[str]:
    all_names = list(subset["task_names"])
    if not requested:
        return all_names
    available = set(all_names)
    missing = [name for name in requested if name not in available]
    if missing:
        raise ValueError(
            f"tasks not in Multi-SWE L1 subset: {', '.join(missing[:5])}"
        )
    return list(dict.fromkeys(requested))


def build_multi_swe_command(
    *,
    model: str,
    task_names: list[str],
    dataset: str = "multi-swe-flash",
    max_turns: int = 16,
    thinking: str = "medium",
    tool_profile: str | None = "headless",
    verify: str | None = None,
    sandbox: bool = False,
    run_code: bool = False,
    defer_tools: bool = False,
    agent_timeout_sec: int | float | str | None = None,
    timeout_multiplier: float = 1.0,
    n_concurrent: int = 4,
    n_samples: int = 1,
    jobs_dir: str = "jobs",
    job_name: str | None = "multi-swe-l1",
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
        task_names=task_names,
        n_concurrent=n_concurrent,
        n_samples=n_samples,
        timeout_multiplier=timeout_multiplier,
        jobs_dir=jobs_dir,
        job_name=job_name,
        harbor_bin=harbor_bin,
    )


# ---------------------------------------------------------------------------
# Empty-patch detection + offline analysis
# ---------------------------------------------------------------------------


def detect_empty_patch(trial_dir: Path | str) -> dict[str, Any]:
    """Detect whether a trial produced no workspace-mutating tool call.

    Uses the real ATIF ``agent/trajectory.json`` first, falling back to
    ``agent/forge.log`` ``[tool]`` records for older runs. Returns
    ``empty=None`` when neither source is available (unknown, excluded from the
    empty-patch denominator).
    """
    summary = classify.summarize_atif_trajectory(Path(trial_dir))
    if not summary.get("present"):
        return {
            "empty": None,
            "source": "",
            "mutating_calls": 0,
            "tool_calls": 0,
            "tool_errors": 0,
        }
    return {
        "empty": int(summary.get("mutating_calls") or 0) == 0,
        "source": summary.get("source") or "",
        "mutating_calls": int(summary.get("mutating_calls") or 0),
        "tool_calls": int(summary.get("tool_calls") or 0),
        "tool_errors": int(summary.get("tool_errors") or 0),
    }


def collect_multi_swe_trials(job_dir: Path | str) -> dict[str, Any]:
    root = Path(job_dir)
    trials: list[dict[str, Any]] = []
    incomplete = 0
    if not root.is_dir():
        return {"trials": trials, "incomplete": 0}
    for trial_dir in sorted(root.iterdir()):
        if not trial_dir.is_dir() or trial_dir.name.startswith("."):
            continue
        if not (trial_dir / "result.json").is_file():
            if (trial_dir / "exception.txt").is_file() or (trial_dir / "agent").is_dir():
                incomplete += 1
            continue
        record = classify.classify_record(classify.extract_trial(trial_dir, root))
        patch = detect_empty_patch(trial_dir)
        trials.append(
            {
                "task": record["task"],
                "trial": record["trial"],
                "category": record["category"],
                "status": "PASS" if record["category"] == "passed" else "FAIL",
                "reward": record.get("reward"),
                "exception_type": record.get("exception_type") or "",
                "empty_patch": patch["empty"],
                "patch_source": patch["source"],
                "mutating_calls": patch["mutating_calls"],
                "tool_calls": patch["tool_calls"],
                "tool_errors": patch["tool_errors"],
                "input_tokens": record.get("input_tokens", 0),
                "output_tokens": record.get("output_tokens", 0),
                "cost_usd": record.get("cost_usd", 0.0),
                "duration_sec": record.get("duration_sec"),
            }
        )
    return {"trials": trials, "incomplete": incomplete}


def compute_empty_patch_summary(
    trials: list[dict[str, Any]],
    incomplete: int = 0,
    *,
    expected_tasks: int = EXPECTED_L1_TASKS,
) -> dict[str, Any]:
    tasks = len(trials)
    passed = sum(1 for t in trials if t.get("status") == "PASS")
    evaluable = [t for t in trials if t.get("empty_patch") is not None]
    empty = sum(1 for t in evaluable if t.get("empty_patch"))
    unknown = tasks - len(evaluable)
    rate = round(100.0 * empty / len(evaluable), 1) if evaluable else 0.0
    return {
        "tasks": tasks,
        "expected_tasks": expected_tasks,
        "passed": passed,
        "overall_pass_rate": round(100.0 * passed / tasks, 1) if tasks else 0.0,
        "empty_patch_trials": empty,
        "evaluable_trials": len(evaluable),
        "unknown_patch_trials": unknown,
        "empty_patch_rate": rate,
        "empty_patch_target_max": EMPTY_PATCH_TARGET_MAX_RATE,
        "empty_patch_target_met": bool(evaluable) and rate < EMPTY_PATCH_TARGET_MAX_RATE,
        "full_subset": tasks >= expected_tasks,
        "incomplete_trials": incomplete,
        "tool_calls": sum(int(t.get("tool_calls") or 0) for t in trials),
        "tool_errors": sum(int(t.get("tool_errors") or 0) for t in trials),
        "input_tokens": sum(int(t.get("input_tokens") or 0) for t in trials),
        "output_tokens": sum(int(t.get("output_tokens") or 0) for t in trials),
        "cost_usd": round(sum(float(t.get("cost_usd") or 0.0) for t in trials), 4),
    }


def build_report(
    *,
    model: str,
    dataset: str,
    subset_tasks: int,
    trials: list[dict[str, Any]],
    incomplete: int,
    command: list[str] | None = None,
    forge_commit: str = "",
) -> dict[str, Any]:
    summary = compute_empty_patch_summary(trials, incomplete)
    compliance = {
        "empty_patch_target_met": summary["empty_patch_target_met"],
        "full_subset": summary["full_subset"],
        "compliant": bool(summary["empty_patch_target_met"] and summary["full_subset"]),
    }
    return {
        "schema_version": 1,
        "suite": "multi-swe-l1",
        "dataset": dataset,
        "forge_commit": forge_commit,
        "model": model,
        "measured_at": datetime.now(timezone.utc).strftime("%Y-%m-%d"),
        "subset_task_count": subset_tasks,
        "command": command or [],
        "summary": summary,
        "compliance": compliance,
        "trials": trials,
    }


def render_markdown(report: dict[str, Any]) -> str:
    summary = report.get("summary") or {}
    compliance = report.get("compliance") or {}
    lines = [
        "# Multi-SWE L1-40 复测报告",
        "",
        f"- 数据集：`{report.get('dataset')}`（子集 {report.get('subset_task_count')} 题）",
        f"- 模型：`{report.get('model') or '未记录'}`",
        f"- 完整 trial：{summary.get('tasks', 0)}（不完整目录 {summary.get('incomplete_trials', 0)}）",
        f"- Pass@1：{summary.get('passed', 0)} / {summary.get('tasks', 0)}"
        f"（{summary.get('overall_pass_rate', 0.0)}%）",
        f"- 空 patch 率：**{summary.get('empty_patch_trials', 0)} / "
        f"{summary.get('evaluable_trials', 0)}（{summary.get('empty_patch_rate', 0.0)}%）**"
        f"（目标 < {summary.get('empty_patch_target_max', EMPTY_PATCH_TARGET_MAX_RATE)}%；"
        f"未知 {summary.get('unknown_patch_trials', 0)}）",
        f"- 合规：{'PASS' if compliance.get('compliant') else 'FAIL'}"
        f"（空 patch 目标 {'✓' if compliance.get('empty_patch_target_met') else '✗'}，"
        f"全量 40 题 {'✓' if compliance.get('full_subset') else '✗'}）",
        "",
        "## 逐题明细",
        "",
        "| 任务 | 状态 | 空 patch | 写工具调用 | 工具调用 | 工具错误 | 费用 |",
        "| --- | --- | --- | ---: | ---: | ---: | ---: |",
    ]
    for trial in sorted(report.get("trials") or [], key=lambda t: t.get("task") or ""):
        empty = trial.get("empty_patch")
        empty_text = "未知" if empty is None else ("是" if empty else "否")
        lines.append(
            f"| `{trial.get('task')}` | {trial.get('status')} | {empty_text} | "
            f"{trial.get('mutating_calls', 0)} | {trial.get('tool_calls', 0)} | "
            f"{trial.get('tool_errors', 0)} | ${float(trial.get('cost_usd') or 0.0):.4f} |"
        )
    lines.append("")
    lines.append(
        "> 空 patch 判定：ATIF `trajectory.json`（优先）或 `forge.log` 中不存在任何写文件工具"
        "（`write_file`/`edit_file`/`multi_edit`/`apply_patch`/`lsp_rename`/`lsp_code_action`）调用。"
    )
    lines.append("")
    return "\n".join(lines)


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        description="Multi-SWE L1-40 复测与空 patch 率统计（M1-2）"
    )
    parser.add_argument("--subset", default=str(DEFAULT_SUBSET))
    parser.add_argument("--model", default=os.environ.get("FORGE_MODEL", ""))
    parser.add_argument("--dataset", default="")
    parser.add_argument("--max-turns", type=int, default=16)
    parser.add_argument("--thinking", default="medium")
    parser.add_argument(
        "--tool-profile",
        default="coding",
        choices=("full", "coding", "headless", "desktop"),
    )
    parser.add_argument("--verify", default="", choices=("", "off", "auto", "always"))
    parser.add_argument("--agent-timeout-sec", default=None)
    parser.add_argument("--sandbox", action="store_true")
    parser.add_argument("--run-code", action="store_true")
    parser.add_argument("--defer-tools", action="store_true")
    parser.add_argument("--timeout-multiplier", type=float, default=1.0)
    parser.add_argument("--n-concurrent", "-n", type=int, default=4)
    parser.add_argument("--n-samples", "-k", type=int, default=1)
    parser.add_argument("--jobs-dir", default="jobs")
    parser.add_argument("--job-name", default="multi-swe-l1")
    parser.add_argument("--harbor-bin", default=None)
    parser.add_argument("--forge-bin", default="")
    parser.add_argument("--expect-version", default=os.environ.get("FORGE_EXPECTED_VERSION", ""))
    parser.add_argument("--expect-commit", default=os.environ.get("FORGE_EXPECTED_COMMIT", ""))
    parser.add_argument(
        "--allow-dirty-binary",
        dest="allow_dirty_binary",
        action="store_true",
        default=None,
    )
    parser.add_argument(
        "--no-allow-dirty-binary",
        dest="allow_dirty_binary",
        action="store_false",
    )
    parser.add_argument(
        "--tasks",
        default="",
        help="逗号分隔任务名（留空=全部 40 题；可用 harness_comparison.tasks 的 14 题切片）",
    )
    parser.add_argument("--list", action="store_true", help="列出 40 题子集")
    parser.add_argument("--dry-run", action="store_true")
    parser.add_argument("--analyze-dir", default="", help="离线分析已有 Harbor job 目录")
    parser.add_argument("--json-out", default="")
    parser.add_argument("--md-out", default="")
    parser.add_argument(
        "--require-target",
        action="store_true",
        help="空 patch 率未达 15%% 目标或未覆盖全量 40 题时返回 1",
    )
    return parser


def _write_outputs(report: dict[str, Any], json_out: str, md_out: str) -> None:
    if json_out:
        path = Path(json_out)
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    if md_out:
        path = Path(md_out)
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(render_markdown(report) + "\n", encoding="utf-8")


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    try:
        subset = load_subset(args.subset)
    except ValueError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 2
    dataset = args.dataset or subset["dataset"]
    requested = [t.strip() for t in args.tasks.split(",") if t.strip()] if args.tasks else None
    try:
        task_names = select_task_names(subset, requested)
    except ValueError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 2

    if args.list:
        print(f"# Multi-SWE L1 subset: {len(task_names)} tasks ({dataset})")
        for name in task_names:
            print(name)
        return 0

    if not args.model and not args.dry_run and not args.analyze_dir:
        print("error: --model (or FORGE_MODEL) is required", file=sys.stderr)
        return 2

    if args.analyze_dir:
        collected = collect_multi_swe_trials(args.analyze_dir)
        report = build_report(
            model=args.model,
            dataset=dataset,
            subset_tasks=len(task_names),
            trials=collected["trials"],
            incomplete=collected["incomplete"],
            forge_commit=(args.expect_commit or "").strip(),
        )
        _write_outputs(report, args.json_out, args.md_out)
        print(render_markdown(report))
        if args.require_target and not report["compliance"]["compliant"]:
            return 1
        return 0

    model = args.model or "openai/MODEL"
    expected_version = (args.expect_version or "").strip() or None
    expected_commit = (args.expect_commit or "").strip() or None
    allow_dirty = common.resolve_allow_dirty_binary(args.allow_dirty_binary)
    if not args.dry_run:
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
        expected_commit = identity["revision"]
        print(f"Forge gate OK: {identity['path']} ({common.format_forge_identity(identity)})")

    cmd = build_multi_swe_command(
        model=model,
        task_names=task_names,
        dataset=dataset,
        max_turns=args.max_turns,
        thinking=args.thinking,
        tool_profile=args.tool_profile,
        verify=args.verify or None,
        sandbox=args.sandbox,
        run_code=args.run_code,
        defer_tools=args.defer_tools,
        agent_timeout_sec=args.agent_timeout_sec,
        timeout_multiplier=args.timeout_multiplier,
        n_concurrent=args.n_concurrent,
        n_samples=args.n_samples,
        jobs_dir=args.jobs_dir,
        job_name=args.job_name or None,
        harbor_bin=args.harbor_bin,
        binary_path=args.forge_bin or None,
        expected_version=expected_version,
        expected_commit=expected_commit,
        allow_dirty_binary=allow_dirty,
    )
    if args.dry_run:
        print(f"Dataset: {dataset} ({len(task_names)} fixed L1 tasks)")
        print(
            f"Policy: max_turns={args.max_turns}, thinking={args.thinking}, "
            f"tool_profile={args.tool_profile}, timeout={args.timeout_multiplier:g}x, "
            f"ATIF=on"
        )
        print(
            f"Target: empty_patch_rate < {EMPTY_PATCH_TARGET_MAX_RATE:.1f}% "
            f"(tasks={len(task_names)}, expected {EXPECTED_L1_TASKS})"
        )
        print(common.format_command(cmd))
        return 0

    jobs_root = Path(args.jobs_dir)
    started = time.time()
    code = common.run_command(cmd, env=common.harbor_env(), cwd=common.REPO_ROOT)
    job_dir = common.latest_job_dir(jobs_root, since=started - 5)
    if job_dir is None:
        print("warning: no new Harbor job directory found for Multi-SWE analysis", file=sys.stderr)
        return code or 1
    collected = collect_multi_swe_trials(job_dir)
    report = build_report(
        model=model,
        dataset=dataset,
        subset_tasks=len(task_names),
        trials=collected["trials"],
        incomplete=collected["incomplete"],
        command=cmd,
        forge_commit=expected_commit or "",
    )
    json_out = args.json_out or f"eval-reports/multi-swe-l1-{args.job_name}.json"
    md_out = args.md_out or f"eval-reports/multi-swe-l1-{args.job_name}.md"
    _write_outputs(report, json_out, md_out)
    print(f"Multi-SWE report written: {json_out} / {md_out}")
    if args.require_target and not report["compliance"]["compliant"]:
        return 1
    return code


if __name__ == "__main__":
    raise SystemExit(main())
