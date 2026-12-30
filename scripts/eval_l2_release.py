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
from typing import Any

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


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description="L2 发版全量评测（terminal-bench@2.0，89 题）")
    parser.add_argument("--model", default=os.environ.get("FORGE_MODEL", ""))
    parser.add_argument("--dataset", default=common.DEFAULT_DATASET)
    parser.add_argument("--tag", default="", help="版本标签，例如 v1.1.0，用于报告文件名与 job 名")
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
