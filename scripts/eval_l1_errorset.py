#!/usr/bin/env python3
"""L1 错题集回归：重跑 Terminal-Bench 2.0 v1.0.0 的 27 道非 PASS 题。

任务清单从 ``docs/eval-baselines/terminal-bench-2.0-v1.0.0.json`` 的
``summary.failure_breakdown`` 提取，默认使用 ``max_turns=128``、ATIF 轨迹导出
(ForgeAgent 自动写入 ``agent/trajectory.json``) 与可配置超时倍率。

示例::

    python scripts/eval_l1_errorset.py --list
    python scripts/eval_l1_errorset.py --select 12 --dry-run --model openai/<model>
    python scripts/eval_l1_errorset.py --model openai/<model> \\
        --agent-timeout-multiplier 1.5 --n-concurrent 4 \\
        --json-out eval-reports/l1.json --md-out eval-reports/l1.md
"""

from __future__ import annotations

import argparse
import json
import os
import sys
import time
from pathlib import Path
from typing import Any

SCRIPTS_DIR = Path(__file__).resolve().parent
if str(SCRIPTS_DIR) not in sys.path:
    sys.path.insert(0, str(SCRIPTS_DIR))

import harbor_eval_common as common  # noqa: E402

FAILURE_GROUPS = (
    ("fail_max_turns_exceeded", "max_turns", "撞 max_turns=64 上限"),
    ("fail_agent_timeout_or_error", "stream_or_agent_error", "流式推理中断 / Agent 异常退出"),
    ("fail_verifier_after_normal_exit", "verifier_failed", "正常退出但未过 Verifier"),
    ("unscored_timeout_errors", "timeout_unscored", "运行或验证超时未出分"),
)

CATEGORY_CHOICES = ("all", "max_turns", "stream_or_agent_error", "verifier_failed", "timeout_unscored")


def load_errorset(baseline_path: Path | str) -> list[dict[str, str]]:
    """Extract the 27 non-PASS tasks grouped by the v1.0.0 baseline failure breakdown."""
    data = json.loads(Path(baseline_path).read_text(encoding="utf-8"))
    breakdown = (data.get("summary") or {}).get("failure_breakdown") or {}
    entries: list[dict[str, str]] = []
    seen: set[str] = set()
    for key, category, label in FAILURE_GROUPS:
        raw_items = breakdown.get(key) or []
        for item in raw_items:
            if isinstance(item, dict):
                task = str(item.get("task") or "").strip()
                exception = str(item.get("exception") or "")
            else:
                task = str(item).strip()
                exception = ""
            if not task or task in seen:
                continue
            seen.add(task)
            entries.append(
                {
                    "task": task,
                    "category": category,
                    "label": label,
                    "baseline_group": key,
                    "exception": exception,
                }
            )
    return entries


def select_tasks(
    entries: list[dict[str, str]],
    *,
    categories: list[str] | None = None,
    tasks: list[str] | None = None,
    limit: int | None = None,
) -> list[dict[str, str]]:
    """Filter/select tasks deterministically.

    ``limit`` samples round-robin across failure categories in baseline order so
    a small subset still covers every failure class.
    """
    selected = list(entries)
    if categories:
        cats = {c for c in categories if c and c != "all"}
        if cats:
            selected = [e for e in selected if e["category"] in cats]
    if tasks:
        wanted = [t.strip() for t in tasks if t.strip()]
        by_task = {e["task"]: e for e in selected}
        unknown = [t for t in wanted if t not in by_task]
        if unknown:
            raise ValueError(f"tasks not in failure set: {', '.join(unknown)}")
        selected = [by_task[t] for t in dict.fromkeys(wanted)]
    if limit is not None and limit < len(selected):
        if limit <= 0:
            raise ValueError("limit must be positive")
        buckets: dict[str, list[dict[str, str]]] = {}
        for entry in selected:
            buckets.setdefault(entry["category"], []).append(entry)
        pick: list[dict[str, str]] = []
        order = [c for c in CATEGORY_CHOICES if c != "all" and c in buckets]
        seen_tasks: set[str] = set()
        while len(pick) < limit:
            progressed = False
            for cat in order:
                bucket = buckets[cat]
                while bucket and bucket[0]["task"] in seen_tasks:
                    bucket.pop(0)
                if not bucket:
                    continue
                entry = bucket.pop(0)
                pick.append(entry)
                seen_tasks.add(entry["task"])
                progressed = True
                if len(pick) >= limit:
                    break
            if not progressed:
                break
        # Restore baseline order for readability and stable command lines.
        canonical = {e["task"]: i for i, e in enumerate(entries)}
        pick.sort(key=lambda e: canonical.get(e["task"], 0))
        selected = pick
    return selected


def build_l1_command(
    *,
    model: str,
    entries: list[dict[str, str]],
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
        task_names=[e["task"] for e in entries],
        n_concurrent=n_concurrent,
        n_samples=n_samples,
        timeout_multiplier=timeout_multiplier,
        agent_timeout_multiplier=agent_timeout_multiplier,
        verifier_timeout_multiplier=verifier_timeout_multiplier,
        jobs_dir=jobs_dir,
        job_name=job_name,
        harbor_bin=harbor_bin,
    )


def render_task_table(entries: list[dict[str, str]]) -> str:
    lines = ["| # | task | 失败类别 | 基线异常 |", "| ---: | --- | --- | --- |"]
    for idx, entry in enumerate(entries, start=1):
        lines.append(
            f"| {idx} | `{entry['task']}` | `{entry['category']}` | {entry.get('exception') or '-'} |"
        )
    return "\n".join(lines)


def run_classifier(job_dir: Path, json_out: str | None, md_out: str | None) -> int:
    cmd = [sys.executable, str(SCRIPTS_DIR / "classify_harbor_failures.py"), "--jobs-dir", str(job_dir)]
    if json_out:
        cmd.extend(["--json-out", json_out])
    if md_out:
        cmd.extend(["--md-out", md_out])
    return common.run_command(cmd, echo=True)


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description="L1 错题集回归（27 道非 PASS 题）")
    parser.add_argument("--baseline", default=str(common.DEFAULT_BASELINE))
    parser.add_argument("--model", default=os.environ.get("FORGE_MODEL", ""))
    parser.add_argument("--dataset", default=common.DEFAULT_DATASET)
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
    parser.add_argument("--sandbox", action="store_true", help="开启 Forge 内层沙箱（默认关闭）")
    parser.add_argument("--run-code", action="store_true")
    parser.add_argument("--defer-tools", action="store_true")
    parser.add_argument("--timeout-multiplier", type=float, default=1.0)
    parser.add_argument("--agent-timeout-multiplier", type=float, default=None)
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
    parser.add_argument("--tasks", default="", help="逗号分隔的显式任务名")
    parser.add_argument(
        "--category",
        action="append",
        choices=CATEGORY_CHOICES,
        default=None,
        help="只选某一失败类别（可重复）",
    )
    parser.add_argument("--select", type=int, default=None, help="按类别轮询抽取 N 题（精选子集）")
    parser.add_argument("--list", action="store_true", help="列出 27 道错题及分类后退出")
    parser.add_argument("--dry-run", action="store_true", help="只打印命令与环境变量，不调用 Harbor")
    parser.add_argument("--manifest-out", default="", help="把选中的任务与命令写入 JSON")
    parser.add_argument("--json-out", default="", help="运行后失败聚类 JSON 输出路径")
    parser.add_argument("--md-out", default="", help="运行后失败聚类 Markdown 输出路径")
    parser.add_argument("--no-classify", action="store_true", help="运行后不自动做失败聚类")
    return parser


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    try:
        entries = load_errorset(args.baseline)
    except (OSError, json.JSONDecodeError) as exc:
        print(f"error: failed to load baseline {args.baseline}: {exc}", file=sys.stderr)
        return 2
    if not entries:
        print(f"error: no failure tasks found in {args.baseline}", file=sys.stderr)
        return 2

    task_filter = [t for t in args.tasks.split(",") if t.strip()]
    try:
        selected = select_tasks(entries, categories=args.category, tasks=task_filter or None, limit=args.select)
    except ValueError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 2

    if args.list:
        print(render_task_table(selected))
        return 0

    if not args.model:
        if not args.dry_run:
            print("error: --model (or FORGE_MODEL) is required", file=sys.stderr)
            return 2
        model = "openai/MODEL"
    else:
        model = args.model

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
    agent_binary = args.forge_bin or None

    cmd = build_l1_command(
        model=model,
        entries=selected,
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
        job_name=args.job_name or None,
        harbor_bin=args.harbor_bin,
        binary_path=agent_binary,
        expected_version=expected_version,
        expected_commit=expected_commit,
        allow_dirty_binary=allow_dirty_binary,
    )
    manifest = {
        "tier": "L1",
        "dataset": args.dataset,
        "model": model,
        "max_turns": args.max_turns,
        "thinking": args.thinking,
        "tool_profile": args.tool_profile,
        "verify": args.verify or None,
        "agent_timeout_sec": args.agent_timeout_sec,
        "timeout_multiplier": args.timeout_multiplier,
        "agent_timeout_multiplier": args.agent_timeout_multiplier,
        "trial_policy": "max_turns=128; ATIF trajectory.json exported by ForgeAgent",
        "count": len(selected),
        "tasks": selected,
        "command": cmd,
        "env": {
            "PYTHONPATH": "<repo-root>",
            "OPENAI_API_KEY / ANTHROPIC_API_KEY / FORGE_API_KEY": "按模型 provider 设置",
        },
    }
    if identity is not None:
        manifest["forge_binary"] = identity
    if args.manifest_out:
        out = Path(args.manifest_out)
        out.parent.mkdir(parents=True, exist_ok=True)
        out.write_text(json.dumps(manifest, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")

    if args.dry_run:
        print(render_task_table(selected))
        print()
        print(f"Tasks: {len(selected)} (max_turns={args.max_turns}, ATIF=on)")
        print("Environment: PYTHONPATH=<repo-root>; OPENAI_API_KEY / OPENAI_BASE_URL as needed")
        gate_bin = args.forge_bin or str(common.default_linux_forge_bin())
        print(
            f"Forge gate: {gate_bin} (--version + embedded vcs.revision vs HEAD, clean tree)"
        )
        print(common.format_command(cmd))
        return 0

    jobs_root = Path(args.jobs_dir)
    started = time.time()
    code = common.run_command(cmd, env=common.harbor_env(), cwd=common.REPO_ROOT)
    if not args.no_classify:
        job_dir = common.latest_job_dir(jobs_root, since=started - 5)
        if job_dir is not None:
            run_classifier(job_dir, args.json_out or None, args.md_out or None)
        else:
            print("warning: no new Harbor job directory found for classification", file=sys.stderr)
    return code


if __name__ == "__main__":
    raise SystemExit(main())
