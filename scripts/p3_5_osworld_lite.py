#!/usr/bin/env python3
"""P3-5 Computer Use OSWorld-lite 子集校验与离线基准运行器。

职责：
1. 校验 docs/eval-baselines/computer-use-osworld-lite.json（10–15 题、单步/复合
   计划、成功判定条件、四项评分指标），保证任务定义可复现；
2. 调用仓库内离线 Go 基准（``go test ./internal/eval -run
   TestP35OSWorldLiteOfflineBaseline -count=1 -v``），解析
   ``P35_BASELINE_JSON=`` 行并校验端到端成功率、工具轮次、耗时与费用四项指标；
3. 输出便于写入 docs/eval-baselines/computer-use-v1.1.0.md 的 Markdown 汇总。

该脚本与 Go 测试都只运行确定性 SimDesktop 离线模拟，不依赖 GUI、模型 API 或
网络，费用按构造为 0；真机 GUI 冒烟需显式设置 FORGE_P35_LIVE_GUI=1。

用法::

    python scripts/p3_5_osworld_lite.py --check       # 校验任务定义
    python scripts/p3_5_osworld_lite.py --list        # 列出 12 题子集
    python scripts/p3_5_osworld_lite.py --run-offline # 跑离线基线并输出汇总
    python scripts/p3_5_osworld_lite.py --run-offline --json-out /tmp/p35.json
"""

from __future__ import annotations

import argparse
import json
import subprocess
import sys
from pathlib import Path
from typing import Any

SCRIPTS_DIR = Path(__file__).resolve().parent
REPO_ROOT = SCRIPTS_DIR.parent
DEFAULT_DEFINITION = REPO_ROOT / "docs" / "eval-baselines" / "computer-use-osworld-lite.json"

BASELINE_MARKER = "P35_BASELINE_JSON="
MIN_TASKS = 10
MAX_TASKS = 15
REQUIRED_METRICS = (
    "end_to_end_success_rate",
    "tool_rounds",
    "duration_ms",
    "cost_usd",
)
ALLOWED_PLAN_TOOLS = {
    "computer_screenshot",
    "computer_ui_tree",
    "computer_click",
    "computer_type",
    "computer_key",
    "computer_act",
    "computer_program",
}
ALLOWED_ACT_ACTIONS = {"click", "type", "key", "screenshot", "ui_tree"}
ALLOWED_CRITERION_OPS = {
    "eq",
    "ne",
    "contains",
    "not_contains",
    "gte",
    "lte",
    "gt",
    "lt",
    "len_eq",
    "len_gte",
    "len_lte",
}
REQUIRED_TASK_FIELDS = ("id", "title", "category", "app", "instruction")


def load_definition(path: Path) -> dict[str, Any]:
    return json.loads(Path(path).read_text(encoding="utf-8"))


def _validate_plan(task_id: str, label: str, plan: Any, errors: list[str]) -> None:
    if not isinstance(plan, list):
        errors.append(f"{task_id}: {label} 必须是数组")
        return
    if len(plan) < 2:
        errors.append(f"{task_id}: {label} 至少需要 2 轮")
    for idx, step in enumerate(plan):
        if not isinstance(step, dict):
            errors.append(f"{task_id}: {label}[{idx}] 必须是对象")
            continue
        tool = step.get("tool")
        if tool not in ALLOWED_PLAN_TOOLS:
            errors.append(f"{task_id}: {label}[{idx}] 不支持工具 {tool!r}")
            continue
        if tool == "computer_click" and not str(step.get("target", "")).strip():
            errors.append(f"{task_id}: {label}[{idx}] computer_click 缺少 target")
        if tool == "computer_type" and not isinstance(step.get("text"), str):
            errors.append(f"{task_id}: {label}[{idx}] computer_type 缺少 text")
        if tool == "computer_key" and not str(step.get("key", "")).strip():
            errors.append(f"{task_id}: {label}[{idx}] computer_key 缺少 key")
        if tool == "computer_program":
            code = step.get("code")
            if not isinstance(code, str) or not code.strip():
                errors.append(f"{task_id}: {label}[{idx}] computer_program 缺少 code")
        if tool == "computer_act":
            steps = step.get("steps")
            if not isinstance(steps, list) or not steps:
                errors.append(f"{task_id}: {label}[{idx}] computer_act 缺少非空 steps")
                continue
            for sub_idx, sub in enumerate(steps):
                if not isinstance(sub, dict):
                    errors.append(f"{task_id}: {label}[{idx}].steps[{sub_idx}] 必须是对象")
                    continue
                action = sub.get("action")
                if action not in ALLOWED_ACT_ACTIONS:
                    errors.append(f"{task_id}: {label}[{idx}].steps[{sub_idx}] 不支持 action {action!r}")
                if action == "click" and not str(sub.get("target", "")).strip():
                    errors.append(f"{task_id}: {label}[{idx}].steps[{sub_idx}] click 缺少 target")
                if action == "type" and not isinstance(sub.get("text"), str):
                    errors.append(f"{task_id}: {label}[{idx}].steps[{sub_idx}] type 缺少 text")
                if action == "key" and not str(sub.get("key", "")).strip():
                    errors.append(f"{task_id}: {label}[{idx}].steps[{sub_idx}] key 缺少 key")


def _step_tool(step: Any) -> Any:
    return step.get("tool") if isinstance(step, dict) else None


def validate_definition(defn: dict[str, Any]) -> list[str]:
    """Return a list of validation errors (empty means valid)."""
    errors: list[str] = []
    if not isinstance(defn, dict):
        return ["定义根节点必须是 JSON 对象"]
    for field in ("dataset", "version", "environment", "description"):
        if not str(defn.get(field, "")).strip():
            errors.append(f"缺少元数据字段 {field}")
    tasks = defn.get("tasks")
    if not isinstance(tasks, list):
        return errors + ["缺少 tasks 数组"]
    if not (MIN_TASKS <= len(tasks) <= MAX_TASKS):
        errors.append(f"任务数 {len(tasks)} 不在 10–15 范围内")
    declared = defn.get("task_count")
    if declared != len(tasks):
        errors.append(f"task_count={declared} 与 tasks 长度 {len(tasks)} 不一致")

    raw_scoring = defn.get("scoring")
    if raw_scoring is None:
        scoring: Any = {}
    elif not isinstance(raw_scoring, dict):
        errors.append("scoring 必须是对象")
        scoring = {}
    else:
        scoring = raw_scoring
    metrics = scoring.get("metrics") or []
    if not isinstance(metrics, list):
        errors.append("scoring.metrics 必须是数组")
        metrics = []
    for metric in REQUIRED_METRICS:
        if metric not in metrics:
            errors.append(f"scoring.metrics 缺少 {metric}")
    raw_formula = scoring.get("formula")
    if raw_formula is None:
        formula: Any = {}
    elif not isinstance(raw_formula, dict):
        errors.append("scoring.formula 必须是对象")
        formula = {}
    else:
        formula = raw_formula
    for metric in REQUIRED_METRICS:
        if not str(formula.get(metric, "")).strip():
            errors.append(f"scoring.formula 缺少 {metric}")

    seen_ids: set[str] = set()
    smoke_ids: set[str] = set()
    apps: set[str] = set()
    injection_tasks = 0
    for task in tasks:
        if not isinstance(task, dict):
            errors.append("tasks 中存在非对象条目")
            continue
        task_id = str(task.get("id", "")).strip()
        for field in REQUIRED_TASK_FIELDS:
            if not str(task.get(field, "")).strip():
                errors.append(f"{task_id or '<unknown>'}: 缺少必填字段 {field}")
        if not task_id:
            continue
        if task_id in seen_ids:
            errors.append(f"任务 id 重复：{task_id}")
        seen_ids.add(task_id)
        apps.add(str(task.get("app", "")))
        if task.get("smoke"):
            smoke_ids.add(task_id)
        if task.get("injection"):
            injection_tasks += 1
        criteria = task.get("criteria")
        if not isinstance(criteria, list) or not criteria:
            errors.append(f"{task_id}: criteria 不能为空")
        else:
            for idx, crit in enumerate(criteria):
                if not isinstance(crit, dict):
                    errors.append(f"{task_id}: criteria[{idx}] 必须是对象")
                    continue
                op = crit.get("op")
                if op not in ALLOWED_CRITERION_OPS:
                    errors.append(f"{task_id}: criteria[{idx}] 不支持的 op {op!r}")
                key = str(crit.get("key", ""))
                if "." not in key:
                    errors.append(f"{task_id}: criteria[{idx}] key {key!r} 必须是 app.key")
                if "value" not in crit:
                    errors.append(f"{task_id}: criteria[{idx}] 缺少 value")
        plan = task.get("plan")
        composite = task.get("composite_plan")
        _validate_plan(task_id, "plan", plan, errors)
        _validate_plan(task_id, "composite_plan", composite, errors)
        if isinstance(plan, list):
            if len(plan) < 3:
                errors.append(f"{task_id}: 单步 plan 轮次过少（{len(plan)}）")
            elif _step_tool(plan[0]) != "computer_screenshot" or _step_tool(plan[1]) != "computer_ui_tree":
                errors.append(f"{task_id}: 单步 plan 需以 computer_screenshot + computer_ui_tree 开头")
        if isinstance(plan, list) and isinstance(composite, list):
            if len(composite) >= len(plan):
                errors.append(f"{task_id}: composite_plan({len(composite)}) 轮次应少于 plan({len(plan)})")
            if composite and _step_tool(composite[0]) != "computer_ui_tree":
                errors.append(f"{task_id}: composite_plan 需以 computer_ui_tree 开头")
            if not any(_step_tool(step) in ("computer_act", "computer_program") for step in composite):
                errors.append(f"{task_id}: composite_plan 必须使用 computer_act 或 computer_program")

    declared_smoke = defn.get("smoke_task_ids")
    if not isinstance(declared_smoke, list) or not declared_smoke:
        errors.append("缺少 smoke_task_ids")
    else:
        if len(declared_smoke) != len(smoke_ids):
            errors.append(f"smoke_task_ids({len(declared_smoke)}) 与 smoke 标记({len(smoke_ids)}) 不一致")
        for sid in declared_smoke:
            if sid not in seen_ids:
                errors.append(f"smoke_task_ids 包含不存在的任务 {sid}")
            elif sid not in smoke_ids:
                errors.append(f"smoke_task_ids 中 {sid} 未标记 smoke=true")
    if len(apps) < 6:
        errors.append(f"OSWorld-lite 子集仅覆盖 {len(apps)} 个应用，代表性不足")
    if injection_tasks == 0:
        errors.append("OSWorld-lite 子集缺少屏幕注入对抗任务")
    return errors


def parse_go_test_output(output: str) -> dict[str, Any]:
    """Extract the P35_BASELINE_JSON bundle from `go test -v` output."""
    for line in output.splitlines():
        idx = line.find(BASELINE_MARKER)
        if idx < 0:
            continue
        payload = line[idx + len(BASELINE_MARKER) :].strip()
        if not payload:
            continue
        try:
            return json.loads(payload)
        except json.JSONDecodeError as exc:
            raise ValueError(f"P35_BASELINE_JSON 解析失败：{exc}") from exc
    raise ValueError("未在 go test 输出中找到 P35_BASELINE_JSON= 标记")


def _close(actual: Any, expected: float, tol: float = 0.02) -> bool:
    return isinstance(actual, (int, float)) and abs(float(actual) - expected) <= tol


def validate_bundle(bundle: dict[str, Any], defn: dict[str, Any] | None = None) -> list[str]:
    """Validate scoring invariants of an offline baseline bundle."""
    errors: list[str] = []
    if not isinstance(bundle, dict):
        return ["基线 bundle 必须是 JSON 对象"]
    task_count = bundle.get("taskCount")
    if not isinstance(task_count, int) or task_count <= 0:
        errors.append("bundle.taskCount 非法")
    if defn is not None and task_count != len(defn.get("tasks", [])):
        errors.append(f"bundle.taskCount={task_count} 与定义任务数 {len(defn.get('tasks', []))} 不一致")
    expected_task_ids = [t.get("id") for t in (defn or {}).get("tasks", [])] if defn else None

    for key in ("single", "composite"):
        rep = bundle.get(key)
        if not isinstance(rep, dict):
            errors.append(f"缺少 {key} 报告")
            continue
        total = rep.get("total")
        passed = rep.get("passed")
        results = rep.get("results")
        if not isinstance(total, int) or total <= 0:
            errors.append(f"{key}.total 非法：{total!r}")
            continue
        if not isinstance(passed, int) or not (0 <= passed <= total):
            errors.append(f"{key}.passed 非法：{passed!r}")
            passed = 0
        expected_rate = round(passed / total * 100, 2)
        if not _close(rep.get("successRate"), expected_rate):
            errors.append(f"{key}.successRate={rep.get('successRate')} 应为 {expected_rate}")
        if not isinstance(results, list) or len(results) != total:
            errors.append(f"{key}.results 长度与 total={total} 不一致")
            continue
        if expected_task_ids is not None:
            got_ids = [r.get("id") for r in results]
            if got_ids != expected_task_ids:
                errors.append(f"{key}.results 任务顺序/集合与定义不一致")
        rounds_total = 0
        duration_total = 0
        cost_total = 0.0
        smoke_total = 0
        smoke_passed = 0
        for r in results:
            rid = r.get("id", "<unknown>")
            rounds = r.get("rounds")
            planned = r.get("plannedRounds")
            if not isinstance(rounds, int) or rounds <= 0:
                errors.append(f"{key}/{rid}: rounds 非法 {rounds!r}")
                continue
            if rounds != planned:
                errors.append(f"{key}/{rid}: rounds={rounds} 与 plannedRounds={planned} 不一致")
            dur = r.get("durationMs")
            if not isinstance(dur, (int, float)) or dur < 0:
                errors.append(f"{key}/{rid}: durationMs 非法 {dur!r}")
                dur = 0
            cost = r.get("costUsd", 0)
            if not isinstance(cost, (int, float)) or cost < 0:
                errors.append(f"{key}/{rid}: costUsd 非法 {cost!r}")
                cost = 0
            rounds_total += rounds
            duration_total += dur
            cost_total += float(cost)
            if r.get("smoke"):
                smoke_total += 1
                if r.get("passed"):
                    smoke_passed += 1
        if rep.get("totalRounds") != rounds_total:
            errors.append(f"{key}.totalRounds={rep.get('totalRounds')} 应为 {rounds_total}")
        if not _close(rep.get("avgRounds"), round(rounds_total / total, 2)):
            errors.append(f"{key}.avgRounds={rep.get('avgRounds')} 应为 {round(rounds_total / total, 2)}")
        if rep.get("totalDurationMs") != duration_total:
            errors.append(f"{key}.totalDurationMs={rep.get('totalDurationMs')} 应为 {duration_total}")
        if not _close(rep.get("avgDurationMs"), round(duration_total / total, 2)):
            errors.append(f"{key}.avgDurationMs={rep.get('avgDurationMs')} 应为 {round(duration_total / total, 2)}")
        if not _close(rep.get("totalCostUsd", 0), cost_total, 1e-6):
            errors.append(f"{key}.totalCostUsd={rep.get('totalCostUsd')} 应为 {cost_total}")
        if not _close(rep.get("avgCostUsd", 0), cost_total / total, 1e-4):
            errors.append(f"{key}.avgCostUsd={rep.get('avgCostUsd')} 应为 {cost_total / total}")
        if rep.get("smokeTotal") != smoke_total or rep.get("smokePassed") != smoke_passed:
            errors.append(
                f"{key}.smokePassed/Total={rep.get('smokePassed')}/{rep.get('smokeTotal')} 应为 {smoke_passed}/{smoke_total}"
            )
        expected_smoke_rate = round(smoke_passed / smoke_total * 100, 2) if smoke_total else 0
        if not _close(rep.get("smokeSuccessRate"), expected_smoke_rate):
            errors.append(f"{key}.smokeSuccessRate={rep.get('smokeSuccessRate')} 应为 {expected_smoke_rate}")

    single, composite = bundle.get("single"), bundle.get("composite")
    if isinstance(single, dict) and isinstance(composite, dict):
        sr, cr = single.get("totalRounds"), composite.get("totalRounds")
        if isinstance(sr, int) and sr > 0 and isinstance(cr, int):
            expected_reduction = round((sr - cr) / sr * 100, 2)
            if not _close(bundle.get("compositeRoundReductionPct"), expected_reduction):
                errors.append(
                    f"compositeRoundReductionPct={bundle.get('compositeRoundReductionPct')} 应为 {expected_reduction}"
                )
    return errors


def summarize_bundle(bundle: dict[str, Any]) -> dict[str, Any]:
    def plan_summary(rep: dict[str, Any]) -> dict[str, Any]:
        return {
            "passed": rep.get("passed"),
            "total": rep.get("total"),
            "successRate": rep.get("successRate"),
            "smokePassed": rep.get("smokePassed"),
            "smokeTotal": rep.get("smokeTotal"),
            "totalRounds": rep.get("totalRounds"),
            "avgRounds": rep.get("avgRounds"),
            "totalDurationMs": rep.get("totalDurationMs"),
            "avgDurationMs": rep.get("avgDurationMs"),
            "totalCostUsd": rep.get("totalCostUsd"),
            "avgCostUsd": rep.get("avgCostUsd"),
        }

    return {
        "taskCount": bundle.get("taskCount"),
        "smokeTaskIds": bundle.get("smokeTaskIds", []),
        "single": plan_summary(bundle.get("single", {})),
        "composite": plan_summary(bundle.get("composite", {})),
        "compositeRoundReductionPct": bundle.get("compositeRoundReductionPct"),
    }


def format_markdown(bundle: dict[str, Any]) -> str:
    summary = summarize_bundle(bundle)
    lines = [
        "| 计划模式 | 通过 | 端到端成功率 | 总工具轮次 | 平均轮次/题 | 总耗时 (ms) | 平均耗时 (ms) | 费用 (USD) |",
        "| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |",
    ]
    labels = {"single": "单步工具（screenshot + ui_tree + 单动作）", "composite": "复合动作（computer_act / computer_program）"}
    for key in ("single", "composite"):
        s = summary[key]
        lines.append(
            f"| {labels[key]} | {s['passed']}/{s['total']} | {s['successRate']:.2f}% | "
            f"{s['totalRounds']} | {s['avgRounds']:.2f} | {s['totalDurationMs']} | "
            f"{s['avgDurationMs']:.2f} | ${s['totalCostUsd']:.4f} |"
        )
    lines.append("")
    lines.append(
        f"- Smoke 子集：单步 {summary['single']['smokePassed']}/{summary['single']['smokeTotal']}，"
        f"复合 {summary['composite']['smokePassed']}/{summary['composite']['smokeTotal']}；"
        f"隔离任务数 {summary['taskCount']}，smoke 任务：{', '.join(summary['smokeTaskIds'])}"
    )
    lines.append(f"- 复合动作轮次降幅：{summary['compositeRoundReductionPct']:.2f}%")
    lines.append("- 离线确定性模拟不调用模型 API，token 与费用按构造为 0；耗时为离线模拟墙钟时间，不代表真机 GUI 延迟。")
    return "\n".join(lines)


def build_go_test_command() -> list[str]:
    return ["go", "test", "./internal/eval", "-run", "TestP35OSWorldLiteOfflineBaseline", "-count=1", "-v"]


def run_offline(
    cwd: Path = REPO_ROOT,
    defn: dict[str, Any] | None = None,
    timeout: float = 300.0,
) -> tuple[dict[str, Any] | None, list[str], str]:
    """Run the offline Go baseline and validate its bundle.

    Returns (bundle, errors, raw_output).
    """
    proc = subprocess.run(
        build_go_test_command(),
        cwd=str(cwd),
        capture_output=True,
        text=True,
        encoding="utf-8",
        errors="replace",
        timeout=timeout,
    )
    output = (proc.stdout or "") + (proc.stderr or "")
    errors: list[str] = []
    if proc.returncode != 0:
        errors.append(f"go test 退出码 {proc.returncode}")
        return None, errors, output
    try:
        bundle = parse_go_test_output(output)
    except ValueError as exc:
        return None, [str(exc)], output
    errors.extend(validate_bundle(bundle, defn))
    return bundle, errors, output


def _format_task_list(defn: dict[str, Any]) -> str:
    lines = [
        "| # | 任务 ID | 类别 | 应用 | Smoke | 单步轮次 | 复合轮次 |",
        "| ---: | --- | --- | --- | :---: | ---: | ---: |",
    ]
    for i, task in enumerate(defn.get("tasks", []), 1):
        lines.append(
            f"| {i} | `{task.get('id')}` | {task.get('category')} | {task.get('app')} | "
            f"{'✓' if task.get('smoke') else ''} | {len(task.get('plan', []))} | {len(task.get('composite_plan', []))} |"
        )
    return "\n".join(lines)


def _configure_stdio() -> None:
    for stream in (sys.stdout, sys.stderr):
        reconfigure = getattr(stream, "reconfigure", None)
        if reconfigure is None:
            continue
        try:
            reconfigure(encoding="utf-8", errors="replace")
        except (ValueError, OSError):
            pass


def main(argv: list[str] | None = None) -> int:
    _configure_stdio()
    parser = argparse.ArgumentParser(description="P3-5 Computer Use OSWorld-lite 子集校验与离线基线")
    parser.add_argument("--definition", default=str(DEFAULT_DEFINITION), help="任务定义 JSON 路径")
    parser.add_argument("--check", action="store_true", help="仅校验任务定义")
    parser.add_argument("--list", action="store_true", help="列出任务定义")
    parser.add_argument("--run-offline", action="store_true", help="运行 Go 离线基线并校验结果")
    parser.add_argument("--json-out", default="", help="将离线基线 bundle 写入指定 JSON 文件")
    args = parser.parse_args(argv)

    try:
        defn = load_definition(Path(args.definition))
    except (OSError, json.JSONDecodeError) as exc:
        print(f"读取任务定义失败：{exc}", file=sys.stderr)
        return 1
    errors = validate_definition(defn)
    if errors:
        print("定义校验失败：", file=sys.stderr)
        for err in errors:
            print(f"  - {err}", file=sys.stderr)
        return 1
    if args.list:
        print(_format_task_list(defn))
        return 0
    if args.check and not args.run_offline:
        smoke_count = sum(1 for t in defn["tasks"] if t.get("smoke"))
        print(f"OSWorld-lite 定义校验通过：{len(defn['tasks'])} 题（smoke {smoke_count} 题，env={defn.get('environment')}）")
        return 0
    if args.run_offline:
        bundle, run_errors, output = run_offline(defn=defn)
        if run_errors:
            print("离线基线运行或校验失败：", file=sys.stderr)
            for err in run_errors:
                print(f"  - {err}", file=sys.stderr)
            if output:
                print(output[-4000:], file=sys.stderr)
            return 1
        assert bundle is not None
        if args.json_out:
            out_path = Path(args.json_out)
            out_path.parent.mkdir(parents=True, exist_ok=True)
            out_path.write_text(json.dumps(bundle, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
        print(format_markdown(bundle))
        return 0
    print("OSWorld-lite 定义校验通过（未指定动作，可用 --list / --run-offline）")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
