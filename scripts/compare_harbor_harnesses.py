#!/usr/bin/env python3
"""同模型横向 Harness 对比：生成命令计划并聚合不同 Harness 的 Harbor 结果。

计划模式（默认 ``--dry-run``）读取 ``eval/harbor/harness_comparison.json``，
为 Forge / Terminus-2 / OpenCode / Claude Code / Codex CLI 生成严格同题的
``harbor run`` 命令；聚合模式（``--aggregate <jobs-root>``）读取
``<jobs-root>/<harness-id>/<job>/<trial>/result.json``，输出 Markdown/JSON
对比表（Pass@1、Token、费用、耗时、异常数）。

示例::

    python scripts/compare_harbor_harnesses.py --dry-run
    python scripts/compare_harbor_harnesses.py --run --model openai/<model>
    python scripts/compare_harbor_harnesses.py --aggregate jobs/harness-compare \\
        --json-out eval-reports/harness-compare.json --md-out eval-reports/harness-compare.md
"""

from __future__ import annotations

import argparse
import json
import sys
from datetime import datetime
from pathlib import Path
from typing import Any

SCRIPTS_DIR = Path(__file__).resolve().parent
if str(SCRIPTS_DIR) not in sys.path:
    sys.path.insert(0, str(SCRIPTS_DIR))

import harbor_eval_common as common  # noqa: E402

DEFAULT_CONFIG = common.REPO_ROOT / "eval" / "harbor" / "harness_comparison.json"


def load_config(path: Path | str) -> dict[str, Any]:
    data = json.loads(Path(path).read_text(encoding="utf-8"))
    if not isinstance(data, dict) or not isinstance(data.get("harnesses"), list):
        raise ValueError(f"invalid harness comparison config: {path}")
    return data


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
) -> dict[str, Any]:
    model_name = model or cfg.get("model") or ""
    if not model_name:
        raise ValueError("model is required (config or --model)")
    dataset_name = dataset or cfg.get("dataset") or "harbor-index"
    tasks, n_tasks = _selection_config(
        cfg, tasks_override=tasks_override, n_tasks_override=n_tasks_override
    )
    root = str(jobs_root or (common.REPO_ROOT / "jobs" / "harness-compare"))
    wanted = set(only_harnesses or [])
    plan_entries: list[dict[str, Any]] = []
    for harness in cfg["harnesses"]:
        hid = str(harness.get("id") or harness.get("label") or "")
        if not hid or (wanted and hid not in wanted):
            continue
        agent = str(harness.get("agent") or "")
        if not agent:
            raise ValueError(f"harness {hid!r} has no agent")
        harness_jobs_dir = str(Path(root) / hid)
        kwargs = {str(k): str(v) for k, v in (harness.get("agent_kwargs") or {}).items()}
        cmd = common.build_harbor_run_command(
            model=model_name,
            dataset=dataset_name,
            agent=agent,
            agent_kwargs=kwargs,
            task_names=tasks or None,
            n_tasks=n_tasks if not tasks else None,
            n_concurrent=n_concurrent or int(cfg.get("n_concurrent", 4)),
            n_samples=n_samples or int(cfg.get("n_samples", 1)),
            timeout_multiplier=(
                timeout_multiplier
                if timeout_multiplier is not None
                else float(cfg.get("timeout_multiplier", 1.0))
            ),
            jobs_dir=harness_jobs_dir,
            job_name=f"cmp-{hid}",
            harbor_bin=harbor_bin,
        )
        plan_entries.append(
            {
                "id": hid,
                "label": harness.get("label") or hid,
                "agent": agent,
                "agent_kwargs": kwargs,
                "jobs_dir": harness_jobs_dir,
                "command": cmd,
                "setup": harness.get("setup"),
            }
        )
    return {
        "schema_version": 1,
        "dataset": dataset_name,
        "model": model_name,
        "tasks": tasks,
        "n_tasks": n_tasks,
        "n_concurrent": n_concurrent or int(cfg.get("n_concurrent", 4)),
        "n_samples": n_samples or int(cfg.get("n_samples", 1)),
        "jobs_root": root,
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
        except (OSError, json.JSONDecodeError, TypeError):
            pass
    log = trial_dir / "agent" / "forge.log"
    if log.is_file():
        try:
            text = log.read_text(encoding="utf-8", errors="replace")
            return sum(1 for line in text.splitlines() if line.strip().startswith("[tool]"))
        except OSError:
            return 0
    return 0


def _iter_job_dirs(harness_dir: Path) -> list[Path]:
    if not harness_dir.is_dir():
        return []
    if (harness_dir / "result.json").is_file():
        return [harness_dir]
    jobs = []
    for child in sorted(harness_dir.iterdir()):
        if child.is_dir() and ((child / "result.json").is_file() or any(
            sub.is_dir() for sub in child.iterdir()
        )):
            jobs.append(child)
    return jobs


def aggregate_harness(harness_id: str, harness_dir: Path) -> dict[str, Any]:
    """Aggregate Pass@1 / tokens / cost / duration for one harness's jobs."""
    trials: list[dict[str, Any]] = []
    for job_dir in _iter_job_dirs(harness_dir):
        for trial_dir in sorted(job_dir.iterdir()):
            if not trial_dir.is_dir() or trial_dir.name.startswith("."):
                continue
            result_path = trial_dir / "result.json"
            result: dict[str, Any] = {}
            if result_path.is_file():
                try:
                    loaded = json.loads(result_path.read_text(encoding="utf-8"))
                    if isinstance(loaded, dict):
                        result = loaded
                except (OSError, json.JSONDecodeError):
                    result = {}
            if not result and not (trial_dir / "agent").is_dir():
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
                except (OSError, json.JSONDecodeError):
                    usage = {}
            exc = result.get("exception_info")
            exception_type = exc.get("exception_type") if isinstance(exc, dict) else None

            def number(*candidates: Any) -> float:
                for cand in candidates:
                    if cand is None or isinstance(cand, bool):
                        continue
                    try:
                        return float(cand)
                    except (TypeError, ValueError):
                        continue
                return 0.0

            input_tokens = number(agent_result.get("n_input_tokens"), usage.get("input_tokens"))
            output_tokens = number(agent_result.get("n_output_tokens"), usage.get("output_tokens"))
            cache_tokens = number(agent_result.get("n_cache_tokens"), usage.get("cache_read_tokens"))
            cost_usd = number(agent_result.get("cost_usd"), usage.get("cost_usd"))
            trials.append(
                {
                    "trial": result.get("trial_name") or trial_dir.name,
                    "task": result.get("task_name") or trial_dir.name.split("__", 1)[0],
                    "passed": bool(reward is not None and reward >= 1.0),
                    "reward": reward,
                    "exception_type": exception_type,
                    "input_tokens": int(input_tokens),
                    "output_tokens": int(output_tokens),
                    "cache_tokens": int(cache_tokens),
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
    total_cost = sum(t["cost_usd"] for t in trials)
    total_duration = sum(t["duration_sec"] for t in trials)
    total_tool_calls = sum(t["tool_calls"] for t in trials)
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
        "total_tokens": total_input + total_output,
        "mean_input_tokens": round(total_input / n, 1) if n else 0.0,
        "mean_output_tokens": round(total_output / n, 1) if n else 0.0,
        "cost_usd": round(total_cost, 4),
        "mean_cost_per_task_usd": round(total_cost / n, 4) if n else 0.0,
        "duration_sec": round(total_duration, 1),
        "mean_duration_sec": round(total_duration / n, 1) if n else 0.0,
        "tool_calls": total_tool_calls,
        "mean_tool_calls": round(total_tool_calls / n, 1) if n else 0.0,
        "trials": trials,
    }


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
    dirs: list[Path] = []
    if root.is_dir():
        for child in sorted(root.iterdir()):
            if child.is_dir() and not child.name.startswith(".") and child.name != "reports":
                if _iter_job_dirs(child):
                    dirs.append(child)
    for child in dirs:
        metrics = aggregate_harness(child.name, child)
        metrics["label"] = labels.get(child.name, child.name)
        harnesses.append(metrics)
    return {
        "schema_version": 1,
        "jobs_root": str(root),
        "harnesses": harnesses,
    }


def render_markdown(comparison: dict[str, Any], *, title: str | None = None) -> str:
    lines = [f"# {title or '同模型横向 Harness 对比'}", ""]
    lines.append(
        "> Pass@1 = 通过 trial 数 / 总 trial 数；费用与 Token 来自各 trial 的 "
        "`result.json`（`agent_result`），耗时按 `agent_execution` 或 trial 起止时间估算；"
        "Tool 调用数优先读取 ATIF `trajectory.json`，其次 `forge.log` 的 `[tool]` 行。"
    )
    lines.append("")
    lines.append(
        "| Harness | 题数 | 通过 | Pass@1 | 输入 Tokens | 输出 Tokens | 缓存 Tokens | "
        "总费用 | 单任务均费 | 总耗时(s) | 单任务均耗时(s) | 异常数 | 工具调用 |"
    )
    lines.append("| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |")
    for h in comparison.get("harnesses", []):
        lines.append(
            f"| {h['label']} | {h['n_trials']} | {h['passed']} | {h['pass_at_1']}% | "
            f"{h['input_tokens']:,} | {h['output_tokens']:,} | {h['cache_tokens']:,} | "
            f"${h['cost_usd']:.4f} | ${h['mean_cost_per_task_usd']:.4f} | "
            f"{h['duration_sec']:,.0f} | {h['mean_duration_sec']:,.0f} | {h['errors']} | {h['tool_calls']} |"
        )
    if not comparison.get("harnesses"):
        lines.append("| （无结果） | - | - | - | - | - | - | - | - | - | - | - | - |")
    lines.append("")
    return "\n".join(lines)


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description="同模型 Harness 横向对比")
    parser.add_argument("--config", default=str(DEFAULT_CONFIG))
    parser.add_argument("--model", default=None)
    parser.add_argument("--dataset", default=None)
    parser.add_argument("--tasks", default="", help="逗号分隔任务名（覆盖配置中的 tasks/n_tasks）")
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
    parser.add_argument("--json-out", default="")
    parser.add_argument("--md-out", default="")
    return parser


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    if not args.dry_run and not args.run and not args.aggregate:
        args.dry_run = True

    if args.aggregate:
        try:
            cfg = load_config(args.config)
        except (OSError, ValueError, json.JSONDecodeError):
            cfg = {"harnesses": []}
        result = aggregate_root(args.aggregate, harness_specs=cfg.get("harnesses"))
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
        return 0

    try:
        cfg = load_config(args.config)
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
        )
    except (OSError, ValueError, json.JSONDecodeError) as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 2

    if args.plan_out:
        out = Path(args.plan_out)
        out.parent.mkdir(parents=True, exist_ok=True)
        out.write_text(json.dumps(plan, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")

    if args.dry_run:
        print(f"Dataset: {plan['dataset']} | Model: {plan['model']}")
        if plan["tasks"]:
            print(f"Tasks ({len(plan['tasks'])}): {', '.join(plan['tasks'])}")
        else:
            print(f"Tasks: --n-tasks {plan['n_tasks']} (configure selection.tasks to pin the subset)")
        print(f"n_concurrent={plan['n_concurrent']} n_samples={plan['n_samples']}")
        for entry in plan["harnesses"]:
            print(f"\n## {entry['label']} ({entry['id']}) -> {entry['jobs_dir']}")
            print("$ " + common.format_command(entry["command"]))
            if entry.get("setup"):
                print(f"# setup: {entry['setup']}")
        print("\nEnvironment: PYTHONPATH=<repo-root>; OPENAI_API_KEY / OPENAI_BASE_URL as needed")
        if not args.run:
            return 0

    failures = 0
    for entry in plan["harnesses"]:
        print(f"\n== Running {entry['label']} ({entry['id']})")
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
