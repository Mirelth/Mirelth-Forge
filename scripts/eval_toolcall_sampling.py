#!/usr/bin/env python3
"""BFCL / ITBench 抽样复测与工具调用错误率统计（M1-2）。

两类工具调用基准（BFCL、ITBench）支持：

* 确定性分层抽样（默认 BFCL 50 题、ITBench 30 题、seed=42）：读取本地
  JSON/JSONL 用例文件，按类别轮询 + ``sha256(seed:id)`` 排序抽取，输出可复现
  的 sampling plan；
* 结果分析：读取结果 JSON/JSONL、``<bench>/results.*`` 目录或 Harbor job
  目录（ATIF ``trajectory.json`` / ``forge.log``），统计工具调用错误率；
  可选 ``--baseline`` 对比基线并判定错误率是否显著下降（默认相对降幅 ≥ 20%）。

无数据文件/无模型时 ``--dry-run`` 可离线输出抽样计划；``--require-data`` 强制
数据文件存在。

示例::

    python scripts/eval_toolcall_sampling.py --dry-run --data-dir eval-reports/bfcl-itbench
    python scripts/eval_toolcall_sampling.py --analyze eval-reports/bfcl-itbench \\
        --baseline eval-reports/bfcl-itbench-baseline.json \\
        --json-out eval-reports/bfcl-itbench.json --md-out eval-reports/bfcl-itbench.md
"""

from __future__ import annotations

import argparse
import hashlib
import json
import sys
from pathlib import Path
from typing import Any

SCRIPTS_DIR = Path(__file__).resolve().parent
if str(SCRIPTS_DIR) not in sys.path:
    sys.path.insert(0, str(SCRIPTS_DIR))

import classify_harbor_failures as classify  # noqa: E402

BENCHMARKS = ("bfcl", "itbench")
DEFAULT_SAMPLE_SIZES = {"bfcl": 50, "itbench": 30}
DEFAULT_SEED = 42
MIN_IMPROVEMENT_PCT = 20.0


def load_cases(path: Path | str) -> list[dict[str, str]]:
    """Load benchmark cases from JSON (list or {cases:[...]}) or JSONL."""
    case_path = Path(path)
    try:
        raw = case_path.read_text(encoding="utf-8")
    except OSError as exc:
        raise ValueError(f"cannot read cases file {case_path}: {exc}") from exc
    records: list[Any] = []
    if case_path.suffix.lower() == ".jsonl":
        for lineno, line in enumerate(raw.splitlines(), start=1):
            line = line.strip()
            if not line:
                continue
            try:
                records.append(json.loads(line))
            except json.JSONDecodeError as exc:
                raise ValueError(f"{case_path}:{lineno} invalid JSON: {exc}") from exc
    else:
        try:
            data = json.loads(raw)
        except json.JSONDecodeError as exc:
            raise ValueError(f"{case_path} invalid JSON: {exc}") from exc
        if isinstance(data, dict):
            data = data.get("cases", data.get("tasks", data.get("items", [])))
        if not isinstance(data, list):
            raise ValueError(f"{case_path} must contain a JSON list or {{cases: [...]}}")
        records = data
    cases: list[dict[str, str]] = []
    seen: set[str] = set()
    for idx, item in enumerate(records):
        if not isinstance(item, dict):
            raise ValueError(f"{case_path}: case #{idx} is not an object")
        case_id = str(item.get("id") or item.get("task") or item.get("name") or "").strip()
        if not case_id:
            raise ValueError(f"{case_path}: case #{idx} missing id/task/name")
        if case_id in seen:
            raise ValueError(f"{case_path}: duplicate case id {case_id!r}")
        seen.add(case_id)
        category = str(
            item.get("category") or item.get("group") or item.get("type") or "default"
        ).strip() or "default"
        cases.append({"id": case_id, "category": category})
    return cases


def _rank(seed: int, case_id: str) -> str:
    return hashlib.sha256(f"{seed}:{case_id}".encode("utf-8")).hexdigest()


def sample_cases(
    cases: list[dict[str, str]],
    sample_size: int,
    *,
    seed: int = DEFAULT_SEED,
    categories: list[str] | None = None,
) -> list[dict[str, str]]:
    """Deterministically sample cases, stratifying round-robin by category."""
    if sample_size < 1:
        raise ValueError("sample_size must be >= 1")
    if categories:
        allowed = {c.strip() for c in categories if c.strip()}
        cases = [c for c in cases if c.get("category") in allowed]
    if not cases:
        return []
    by_category: dict[str, list[dict[str, str]]] = {}
    for case in cases:
        by_category.setdefault(case.get("category") or "default", []).append(case)
    for cat in by_category:
        by_category[cat].sort(key=lambda c: (_rank(seed, c["id"]), c["id"]))
    cats = sorted(by_category)
    selected: list[dict[str, str]] = []
    target = min(sample_size, len(cases))
    round_idx = 0
    while len(selected) < target:
        progressed = False
        for cat in cats:
            bucket = by_category[cat]
            if round_idx < len(bucket) and len(selected) < target:
                selected.append(bucket[round_idx])
                progressed = True
        if not progressed:
            break
        round_idx += 1
    selected.sort(key=lambda c: c["id"])
    return selected


def resolve_data_path(
    benchmark: str, *, data_dir: str = "", explicit: str = ""
) -> Path | None:
    if explicit:
        return Path(explicit)
    if data_dir:
        base = Path(data_dir)
        for name in (f"{benchmark}.jsonl", f"{benchmark}.json"):
            candidate = base / name
            if candidate.is_file():
                return candidate
    return None


def build_sampling_plan(
    *,
    benchmarks: list[str],
    data_dir: str = "",
    bfcl_data: str = "",
    itbench_data: str = "",
    sample_bfcl: int = DEFAULT_SAMPLE_SIZES["bfcl"],
    sample_itbench: int = DEFAULT_SAMPLE_SIZES["itbench"],
    seed: int = DEFAULT_SEED,
) -> dict[str, Any]:
    requested = {"bfcl": sample_bfcl, "itbench": sample_itbench}
    explicit = {"bfcl": bfcl_data, "itbench": itbench_data}
    plan: dict[str, Any] = {
        "schema_version": 1,
        "seed": seed,
        "benchmarks": {},
    }
    for benchmark in benchmarks:
        size = int(requested.get(benchmark, DEFAULT_SAMPLE_SIZES.get(benchmark, 10)))
        path = resolve_data_path(
            benchmark, data_dir=data_dir, explicit=explicit.get(benchmark, "")
        )
        entry: dict[str, Any] = {
            "benchmark": benchmark,
            "requested_sample": size,
            "source": str(path) if path else "",
            "status": "data_missing",
            "available": 0,
            "selected": [],
            "selected_ids": [],
            "categories": {},
        }
        if path is not None and path.is_file():
            cases = load_cases(path)
            selected = sample_cases(cases, size, seed=seed)
            categories: dict[str, int] = {}
            for case in selected:
                categories[case["category"]] = categories.get(case["category"], 0) + 1
            entry.update(
                {
                    "status": "ready",
                    "available": len(cases),
                    "selected": selected,
                    "selected_ids": [c["id"] for c in selected],
                    "categories": categories,
                }
            )
        plan["benchmarks"][benchmark] = entry
    return plan


def render_plan_markdown(plan: dict[str, Any]) -> str:
    lines = [
        "# BFCL / ITBench 抽样计划（M1-2）",
        "",
        f"- seed：`{plan.get('seed')}`（同 seed 重跑结果完全一致）",
        "",
        "| 基准 | 状态 | 可用题数 | 抽样数 | 类别分布 |",
        "| --- | --- | ---: | ---: | --- |",
    ]
    for benchmark in BENCHMARKS:
        entry = (plan.get("benchmarks") or {}).get(benchmark)
        if not entry:
            continue
        cats = "、".join(f"{k}:{v}" for k, v in sorted((entry.get("categories") or {}).items()))
        lines.append(
            f"| {benchmark} | {entry.get('status')} | {entry.get('available', 0)} | "
            f"{len(entry.get('selected_ids') or [])} | {cats or '-'} |"
        )
    for benchmark in BENCHMARKS:
        entry = (plan.get("benchmarks") or {}).get(benchmark)
        if not entry or not entry.get("selected_ids"):
            continue
        lines.append("")
        lines.append(f"## {benchmark} 选中题（{len(entry['selected_ids'])}）")
        lines.append("")
        lines.append("、".join(f"`{cid}`" for cid in entry["selected_ids"]))
    lines.append("")
    if any(
        (e.get("status") == "data_missing")
        for e in (plan.get("benchmarks") or {}).values()
    ):
        lines.append(
            "> 数据缺失：提供 `--bfcl-data` / `--itbench-data` 或 `--data-dir` 下的 "
            "`bfcl.jsonl`/`itbench.jsonl` 后重新生成抽样计划。"
        )
        lines.append("")
    return "\n".join(lines)


# ---------------------------------------------------------------------------
# Results analysis
# ---------------------------------------------------------------------------


def _int_field(value: Any) -> int:
    if isinstance(value, bool):
        return int(value)
    if isinstance(value, (int, float)):
        return int(value)
    if isinstance(value, (list, tuple)):
        return len(value)
    try:
        return int(str(value))
    except (TypeError, ValueError):
        return 0


def _record_from_result_entry(item: dict[str, Any], default_benchmark: str = "") -> dict[str, Any] | None:
    case_id = str(
        item.get("id") or item.get("task") or item.get("task_name") or item.get("name") or ""
    ).strip()
    if not case_id:
        return None
    tool_calls = item.get("tool_calls")
    if tool_calls is None:
        tool_calls = item.get("toolCalls")
    if tool_calls is None:
        tool_calls = item.get("n_tool_calls", 0)
    tool_errors = item.get("tool_errors")
    if tool_errors is None:
        tool_errors = item.get("toolErrors")
    if tool_errors is None:
        tool_errors = item.get("n_tool_errors", 0)
    benchmark = str(item.get("benchmark") or default_benchmark or "").strip().lower()
    if not benchmark:
        lower = case_id.lower()
        benchmark = "bfcl" if lower.startswith("bfcl") else (
            "itbench" if lower.startswith("itbench") else "unknown"
        )
    passed = item.get("passed")
    if passed is None and "reward" in item:
        reward = item.get("reward")
        passed = reward is not None and float(reward) >= 1.0
    return {
        "id": case_id,
        "benchmark": benchmark,
        "category": str(item.get("category") or "default"),
        "tool_calls": _int_field(tool_calls),
        "tool_errors": _int_field(tool_errors),
        "passed": bool(passed) if passed is not None else None,
    }


def _read_result_file(path: Path) -> list[dict[str, Any]]:
    try:
        raw = path.read_text(encoding="utf-8")
    except OSError:
        return []
    records: list[Any] = []
    if path.suffix.lower() == ".jsonl":
        for line in raw.splitlines():
            line = line.strip()
            if not line:
                continue
            try:
                records.append(json.loads(line))
            except json.JSONDecodeError:
                continue
    else:
        try:
            data = json.loads(raw)
        except json.JSONDecodeError:
            return []
        if isinstance(data, dict):
            data = data.get("results", data.get("cases", data.get("trials", [])))
        if isinstance(data, list):
            records = data
    out: list[dict[str, Any]] = []
    for item in records:
        if not isinstance(item, dict):
            continue
        default_bench = path.stem.lower()
        if default_bench not in BENCHMARKS:
            default_bench = ""
        record = _record_from_result_entry(item, default_benchmark=default_bench)
        if record is not None:
            out.append(record)
    return out


def _records_from_job_dir(job_dir: Path) -> list[dict[str, Any]]:
    records: list[dict[str, Any]] = []
    for trial_dir in sorted(job_dir.iterdir()):
        if not trial_dir.is_dir() or trial_dir.name.startswith("."):
            continue
        result_path = trial_dir / "result.json"
        if not result_path.is_file():
            continue
        try:
            result = json.loads(result_path.read_text(encoding="utf-8"))
        except (OSError, json.JSONDecodeError):
            continue
        if not isinstance(result, dict):
            continue
        task = str(result.get("task_name") or trial_dir.name.split("__", 1)[0])
        summary = classify.summarize_atif_trajectory(trial_dir)
        reward = None
        verifier = result.get("verifier_result")
        if isinstance(verifier, dict):
            rewards = verifier.get("rewards")
            if isinstance(rewards, dict) and rewards.get("reward") is not None:
                try:
                    reward = float(rewards["reward"])
                except (TypeError, ValueError):
                    reward = None
        record = _record_from_result_entry(
            {
                "id": task,
                "tool_calls": summary.get("tool_calls", 0),
                "tool_errors": summary.get("tool_errors", 0),
                "passed": bool(reward is not None and reward >= 1.0),
            }
        )
        if record is not None:
            records.append(record)
    return records


def load_results(path: Path | str) -> list[dict[str, Any]]:
    """Load result records from a file, a results directory or a Harbor job dir."""
    target = Path(path)
    if target.is_file():
        return _read_result_file(target)
    if not target.is_dir():
        return []
    records: list[dict[str, Any]] = []
    for child in sorted(target.iterdir()):
        if child.is_file() and child.suffix.lower() in (".json", ".jsonl"):
            records.extend(_read_result_file(child))
        elif child.is_dir() and child.name.lower() in BENCHMARKS:
            for sub in sorted(child.iterdir()):
                if sub.is_file() and sub.suffix.lower() in (".json", ".jsonl"):
                    records.extend(_read_result_file(sub))
        elif child.is_dir() and (child / "result.json").is_file():
            record = _records_from_job_dir(target)
            return record
    if records:
        return records
    return _records_from_job_dir(target)


def _aggregate_records(records: list[dict[str, Any]]) -> dict[str, Any]:
    cases = len(records)
    calls = sum(int(r.get("tool_calls") or 0) for r in records)
    errors = sum(int(r.get("tool_errors") or 0) for r in records)
    passed_flags = [r.get("passed") for r in records if r.get("passed") is not None]
    passed = sum(1 for flag in passed_flags if flag)
    return {
        "cases": cases,
        "tool_calls": calls,
        "tool_errors": errors,
        "tool_error_rate": round(100.0 * errors / calls, 2) if calls else 0.0,
        "passed": passed if passed_flags else None,
        "pass_rate": round(100.0 * passed / len(passed_flags), 1) if passed_flags else None,
    }


def _baseline_rate(baseline: dict[str, Any], benchmark: str) -> float | None:
    if not isinstance(baseline, dict):
        return None
    benches = baseline.get("benchmarks")
    if isinstance(benches, dict):
        entry = benches.get(benchmark)
        if isinstance(entry, dict):
            for key in ("tool_error_rate",):
                if isinstance(entry.get(key), (int, float)):
                    return float(entry[key])
    for key in ("tool_error_rate", "error_rate"):
        if isinstance(baseline.get(key), (int, float)):
            return float(baseline[key])
    summary = baseline.get("summary")
    if isinstance(summary, dict):
        for key in ("tool_error_rate", "error_rate"):
            if isinstance(summary.get(key), (int, float)):
                return float(summary[key])
    return None


def compare_with_baseline(
    summary: dict[str, Any],
    benchmark: str,
    baseline: dict[str, Any] | None,
    *,
    min_improvement_pct: float = MIN_IMPROVEMENT_PCT,
) -> dict[str, Any] | None:
    if baseline is None:
        return None
    base_rate = _baseline_rate(baseline, benchmark)
    if base_rate is None:
        return None
    current = float(summary.get("tool_error_rate") or 0.0)
    delta_pp = round(current - base_rate, 2)
    relative = round(100.0 * (base_rate - current) / base_rate, 1) if base_rate > 0 else 0.0
    return {
        "baseline_tool_error_rate": base_rate,
        "current_tool_error_rate": current,
        "delta_pp": delta_pp,
        "relative_reduction_pct": relative,
        "min_improvement_pct": min_improvement_pct,
        "improved": current < base_rate and relative >= min_improvement_pct,
    }


def compute_analysis(
    records: list[dict[str, Any]],
    *,
    baseline: dict[str, Any] | None = None,
    min_improvement_pct: float = MIN_IMPROVEMENT_PCT,
) -> dict[str, Any]:
    by_bench: dict[str, list[dict[str, Any]]] = {}
    for record in records:
        bench = str(record.get("benchmark") or "unknown")
        by_bench.setdefault(bench, []).append(record)
    benchmarks: dict[str, Any] = {}
    for bench in sorted(by_bench):
        summary = _aggregate_records(by_bench[bench])
        comparison = compare_with_baseline(
            summary, bench, baseline, min_improvement_pct=min_improvement_pct
        )
        if comparison is not None:
            summary["baseline_comparison"] = comparison
        benchmarks[bench] = summary
    overall = _aggregate_records(records)
    overall_comparison = compare_with_baseline(
        overall, "all", baseline, min_improvement_pct=min_improvement_pct
    )
    comparisons = [
        entry["baseline_comparison"]
        for entry in benchmarks.values()
        if isinstance(entry.get("baseline_comparison"), dict)
    ]
    if baseline is not None:
        compliance: dict[str, Any] = {
            "baseline_provided": True,
            "improved": bool(comparisons) and all(c["improved"] for c in comparisons)
            if comparisons
            else False,
            "min_improvement_pct": min_improvement_pct,
        }
    else:
        compliance = {
            "baseline_provided": False,
            "improved": None,
            "min_improvement_pct": min_improvement_pct,
        }
    return {
        "schema_version": 1,
        "summary": overall,
        "benchmarks": benchmarks,
        "baseline_comparison": overall_comparison,
        "compliance": compliance,
    }


def render_analysis_markdown(analysis: dict[str, Any]) -> str:
    summary = analysis.get("summary") or {}
    compliance = analysis.get("compliance") or {}
    lines = [
        "# BFCL / ITBench 工具调用复测报告（M1-2）",
        "",
        f"- 样本数：{summary.get('cases', 0)}，工具调用 {summary.get('tool_calls', 0):,}，"
        f"错误 {summary.get('tool_errors', 0):,}，错误率 **{summary.get('tool_error_rate', 0.0)}%**",
        f"- 基线对比："
        + (
            "已提供"
            if compliance.get("baseline_provided")
            else "未提供（加 `--baseline` 可判定错误率是否显著下降）"
        ),
        "",
        "## 分基准统计",
        "",
        "| 基准 | 用例数 | 工具调用 | 工具错误 | 错误率 | 通过率 | 基线错误率 | 相对降幅 | 显著下降 |",
        "| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |",
    ]
    for bench, entry in sorted((analysis.get("benchmarks") or {}).items()):
        comparison = entry.get("baseline_comparison") or {}
        base_rate = comparison.get("baseline_tool_error_rate")
        rel = comparison.get("relative_reduction_pct")
        improved = comparison.get("improved")
        lines.append(
            f"| {bench} | {entry.get('cases', 0)} | {entry.get('tool_calls', 0):,} | "
            f"{entry.get('tool_errors', 0):,} | {entry.get('tool_error_rate', 0.0)}% | "
            f"{entry.get('pass_rate') if entry.get('pass_rate') is not None else '-'} | "
            f"{base_rate if base_rate is not None else '-'} | "
            f"{str(rel) + '%' if rel is not None else '-'} | "
            f"{('✓' if improved else '✗') if improved is not None else '-'} |"
        )
    lines.append("")
    if compliance.get("baseline_provided"):
        lines.append(
            "显著下降判定：当前错误率低于基线且相对降幅 ≥ "
            f"{compliance.get('min_improvement_pct')}% → "
            + ("**PASS**" if compliance.get("improved") else "**FAIL**")
        )
        lines.append("")
    return "\n".join(lines)


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        description="BFCL / ITBench 抽样复测与工具调用错误率统计（M1-2）"
    )
    parser.add_argument("--benchmark", default="all", choices=("bfcl", "itbench", "all"))
    parser.add_argument("--data-dir", default="")
    parser.add_argument("--bfcl-data", default="")
    parser.add_argument("--itbench-data", default="")
    parser.add_argument("--sample", type=int, default=None, help="覆盖两个基准的抽样数")
    parser.add_argument("--sample-bfcl", type=int, default=DEFAULT_SAMPLE_SIZES["bfcl"])
    parser.add_argument("--sample-itbench", type=int, default=DEFAULT_SAMPLE_SIZES["itbench"])
    parser.add_argument("--seed", type=int, default=DEFAULT_SEED)
    parser.add_argument("--plan-out", default="")
    parser.add_argument("--dry-run", action="store_true")
    parser.add_argument("--require-data", action="store_true")
    parser.add_argument("--analyze", default="", help="结果 JSON/JSONL、结果目录或 Harbor job 目录")
    parser.add_argument("--baseline", default="", help="基线结果/统计 JSON")
    parser.add_argument("--min-improvement-pct", type=float, default=MIN_IMPROVEMENT_PCT)
    parser.add_argument("--require-improvement", action="store_true")
    parser.add_argument("--json-out", default="")
    parser.add_argument("--md-out", default="")
    return parser


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    if not args.analyze and not args.dry_run:
        args.dry_run = True

    if args.analyze:
        records = load_results(args.analyze)
        baseline = None
        if args.baseline:
            try:
                baseline = json.loads(Path(args.baseline).read_text(encoding="utf-8"))
            except (OSError, json.JSONDecodeError) as exc:
                print(f"error: cannot read baseline {args.baseline}: {exc}", file=sys.stderr)
                return 2
        if args.require_improvement and baseline is None:
            print("error: --require-improvement requires --baseline", file=sys.stderr)
            return 2
        analysis = compute_analysis(
            records,
            baseline=baseline,
            min_improvement_pct=args.min_improvement_pct,
        )
        markdown = render_analysis_markdown(analysis)
        if args.json_out:
            out = Path(args.json_out)
            out.parent.mkdir(parents=True, exist_ok=True)
            out.write_text(json.dumps(analysis, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
        if args.md_out:
            out = Path(args.md_out)
            out.parent.mkdir(parents=True, exist_ok=True)
            out.write_text(markdown, encoding="utf-8")
        if not args.json_out and not args.md_out:
            print(markdown)
        else:
            s = analysis["summary"]
            print(
                f"analyzed {s['cases']} tool-call cases: calls={s['tool_calls']} "
                f"errors={s['tool_errors']} error_rate={s['tool_error_rate']}%"
            )
        if args.require_improvement and not analysis["compliance"].get("improved"):
            return 1
        return 0

    benchmarks = list(BENCHMARKS) if args.benchmark == "all" else [args.benchmark]
    sample_bfcl = args.sample if args.sample is not None else args.sample_bfcl
    sample_itbench = args.sample if args.sample is not None else args.sample_itbench
    try:
        plan = build_sampling_plan(
            benchmarks=benchmarks,
            data_dir=args.data_dir,
            bfcl_data=args.bfcl_data,
            itbench_data=args.itbench_data,
            sample_bfcl=sample_bfcl,
            sample_itbench=sample_itbench,
            seed=args.seed,
        )
    except ValueError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 2
    plan["dry_run"] = bool(args.dry_run)
    missing = [
        bench
        for bench, entry in plan["benchmarks"].items()
        if entry.get("status") == "data_missing"
    ]
    if args.plan_out:
        out = Path(args.plan_out)
        out.parent.mkdir(parents=True, exist_ok=True)
        out.write_text(json.dumps(plan, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    print(render_plan_markdown(plan))
    if args.require_data and missing:
        print(f"error: missing data for benchmarks: {', '.join(missing)}", file=sys.stderr)
        return 2
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
