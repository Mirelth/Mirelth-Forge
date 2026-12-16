#!/usr/bin/env python3
"""L2 发版基线：全量 terminal-bench@2.0（89 题）评测。

固定 ``max_turns=128``、``thinking=medium``、默认超时倍率 ``1.0x`` 与 ATIF
``trajectory.json`` 导出，用于版本发布前产出正式 Pass@1、token、费用与耗时成绩单。
运行结束后默认调用 ``scripts/classify_harbor_failures.py`` 生成失败聚类报告。

示例::

    python scripts/eval_l2_release.py --dry-run --model openai/<model>
    python scripts/eval_l2_release.py --model openai/<model> --tag v1.1.0 \\
        --n-concurrent 4 --timeout-multiplier 1.0 \\
        --json-out eval-reports/l2-v1.1.0.json --md-out eval-reports/l2-v1.1.0.md
"""

from __future__ import annotations

import argparse
import json
import os
import sys
import time
from pathlib import Path

SCRIPTS_DIR = Path(__file__).resolve().parent
if str(SCRIPTS_DIR) not in sys.path:
    sys.path.insert(0, str(SCRIPTS_DIR))

import harbor_eval_common as common  # noqa: E402
from eval_l1_errorset import run_classifier  # noqa: E402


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


def build_l2_command(
    *,
    model: str,
    dataset: str = common.DEFAULT_DATASET,
    max_turns: int = 128,
    thinking: str = "medium",
    sandbox: bool = False,
    run_code: bool = False,
    defer_tools: bool = False,
    timeout_multiplier: float = 1.0,
    agent_timeout_multiplier: float | None = None,
    verifier_timeout_multiplier: float | None = None,
    n_concurrent: int = 4,
    n_samples: int = 1,
    jobs_dir: str = "jobs",
    job_name: str | None = None,
    harbor_bin: str | None = None,
) -> list[str]:
    return common.build_harbor_run_command(
        model=model,
        dataset=dataset,
        agent=common.FORGE_AGENT,
        agent_kwargs=common.forge_agent_kwargs(
            max_turns=max_turns,
            thinking=thinking,
            sandbox=sandbox,
            run_code=run_code,
            defer_tools=defer_tools,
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


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description="L2 发版全量评测（terminal-bench@2.0，89 题）")
    parser.add_argument("--model", default=os.environ.get("FORGE_MODEL", ""))
    parser.add_argument("--dataset", default=common.DEFAULT_DATASET)
    parser.add_argument("--tag", default="", help="版本标签，例如 v1.1.0，用于报告文件名与 job 名")
    parser.add_argument("--max-turns", type=int, default=128)
    parser.add_argument("--thinking", default="medium")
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
    parser.add_argument("--dry-run", action="store_true")
    parser.add_argument("--json-out", default="", help="失败聚类 JSON 输出路径")
    parser.add_argument("--md-out", default="", help="失败聚类 Markdown 输出路径")
    parser.add_argument("--no-classify", action="store_true")
    return parser


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    if not args.model:
        if not args.dry_run:
            print("error: --model (or FORGE_MODEL) is required", file=sys.stderr)
            return 2
        model = "openai/MODEL"
    else:
        model = args.model

    job_name = args.job_name or (f"release-{args.tag}" if args.tag else None)
    cmd = build_l2_command(
        model=model,
        dataset=args.dataset,
        max_turns=args.max_turns,
        thinking=args.thinking,
        sandbox=args.sandbox,
        run_code=args.run_code,
        defer_tools=args.defer_tools,
        timeout_multiplier=args.timeout_multiplier,
        agent_timeout_multiplier=args.agent_timeout_multiplier,
        verifier_timeout_multiplier=args.verifier_timeout_multiplier,
        n_concurrent=args.n_concurrent,
        n_samples=args.n_samples,
        jobs_dir=args.jobs_dir,
        job_name=job_name,
        harbor_bin=args.harbor_bin,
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
        print("Environment: PYTHONPATH=<repo-root>; OPENAI_API_KEY / OPENAI_BASE_URL as needed")
        print(common.format_command(cmd))
        return 0

    jobs_root = Path(args.jobs_dir)
    started = time.time()
    code = common.run_command(cmd, env=common.harbor_env(), cwd=common.REPO_ROOT)
    if not args.no_classify:
        job_dir = common.latest_job_dir(jobs_root, since=started - 5)
        if job_dir is not None:
            json_out = args.json_out or (
                f"eval-reports/l2-{args.tag}.json" if args.tag else None
            )
            md_out = args.md_out or (f"eval-reports/l2-{args.tag}.md" if args.tag else None)
            run_classifier(job_dir, json_out, md_out)
        else:
            print("warning: no new Harbor job directory found for classification", file=sys.stderr)
    return code


if __name__ == "__main__":
    raise SystemExit(main())
