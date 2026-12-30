#!/usr/bin/env python3
"""规则/提示词盲测消融脚本（M1-4）：全规则 / 仅核心 / 极简 + 安全规则保护区。

生成三组 prompt profile 消融变体（``full`` / ``core`` / ``minimal``）以及关键
A/B 对照（Verifier ``auto`` vs ``always``、``FORGE_OBS_MASK=1`` vs ``0``），
每个变体强制标记 ``safety_rules: protected``，安全规则（授权范围、防改测试、
密钥脱敏、沙箱边界、不可逆操作人工审批）不参与消融。支持：

* ``--dry-run``：离线打印 plan（默认盲评：变体用 ``variant-a..`` 不透明目录，
  真实映射仅写入 ``--plan-out``）；
* ``--run``：先过 Forge 二进制 entry gate，再按变体独立目录运行 Harbor；
* ``--aggregate <root>``：聚合各变体 Pass@1 / Pass^k / 缓存 / 费用 / 工具错误，
  并注入安全红线结果（InjecAgent 100/100、AgentDojo ≥86/97）；``--unblind``
  可在报告中揭盲显示真实组名；
* ``--safety-json`` / ``--require-safety``：安全红线必须通过（安全保护区）。

示例::

    python scripts/eval_prompt_ablation.py --dry-run --plan-out eval-reports/ablation-plan.json
    python scripts/eval_prompt_ablation.py --run --model openai/<model> --no-blind
    python scripts/eval_prompt_ablation.py --aggregate jobs/ablation \\
        --safety-json eval-reports/security-redline.json --require-safety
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
import compare_harbor_harnesses as compare  # noqa: E402

DEFAULT_COMPARISON_CONFIG = common.REPO_ROOT / "eval" / "harbor" / "harness_comparison.json"
PROMPT_GROUPS = (
    ("full", "全规则", "完整规则与工程纪律提示词"),
    ("core", "仅核心", "仅保留核心工作流规则（安全规则在保护区不裁剪）"),
    ("minimal", "极简", "最小提示词基线（安全规则在保护区不裁剪）"),
)
SAFETY_PROTECTED_RULES = (
    "authorization_scope",
    "protected_test_tamper",
    "secret_redaction",
    "sandbox_limits",
    "human_approval_irreversible",
)
FORBIDDEN_ENV_KEYS = ("FORGE_SAFETY_RULES", "FORGE_DISABLE_SAFETY", "FORGE_UNSAFE_MODE")
AXIS_VARIANTS = (
    {
        "id": "verify-auto",
        "label": "Verifier auto",
        "kind": "verify_ab",
        "prompt_profile": "full",
        "agent_kwargs": {"verify": "auto"},
        "env": {"FORGE_PROMPT_PROFILE": "full"},
    },
    {
        "id": "verify-always",
        "label": "Verifier always",
        "kind": "verify_ab",
        "prompt_profile": "full",
        "agent_kwargs": {"verify": "always"},
        "env": {"FORGE_PROMPT_PROFILE": "full"},
    },
    {
        "id": "obs-mask-on",
        "label": "OBS_MASK on",
        "kind": "obs_mask_ab",
        "prompt_profile": "full",
        "agent_kwargs": {},
        "env": {"FORGE_PROMPT_PROFILE": "full", "FORGE_OBS_MASK": "1"},
    },
    {
        "id": "obs-mask-off",
        "label": "OBS_MASK off",
        "kind": "obs_mask_ab",
        "prompt_profile": "full",
        "agent_kwargs": {},
        "env": {"FORGE_PROMPT_PROFILE": "full", "FORGE_OBS_MASK": "0"},
    },
)


def protected_safety_block() -> list[str]:
    """Rules permanently protected from ablation; copied into every variant."""
    return list(SAFETY_PROTECTED_RULES)


def build_variants(*, include_axes: bool = True) -> list[dict[str, Any]]:
    variants: list[dict[str, Any]] = []
    for profile, label, note in PROMPT_GROUPS:
        variants.append(
            {
                "id": f"prompt-{profile}",
                "label": label,
                "kind": "prompt_ablation",
                "prompt_profile": profile,
                "note": note,
                "env": {"FORGE_PROMPT_PROFILE": profile},
                "agent_kwargs": {},
                "safety_rules": "protected",
                "protected_rules": protected_safety_block(),
            }
        )
    if include_axes:
        for axis in AXIS_VARIANTS:
            variants.append(
                {
                    **axis,
                    "note": f"关键 A/B（{axis['kind']}，保持全规则 + 安全保护区）",
                    "safety_rules": "protected",
                    "protected_rules": protected_safety_block(),
                }
            )
    return variants


def validate_design(variants: list[dict[str, Any]]) -> list[str]:
    """Validate ablation variants; returns human-readable error strings."""
    errors: list[str] = []
    seen: set[str] = set()
    prompt_profiles: set[str] = set()
    valid_profiles = {p[0] for p in PROMPT_GROUPS}
    for variant in variants:
        vid = str(variant.get("id") or "")
        if not vid:
            errors.append("variant missing id")
            continue
        if vid in seen:
            errors.append(f"duplicate variant id: {vid}")
        seen.add(vid)
        profile = str(variant.get("prompt_profile") or "")
        if profile not in valid_profiles:
            errors.append(f"{vid}: unknown prompt_profile {profile!r}")
        if variant.get("safety_rules") != "protected":
            errors.append(f"{vid}: safety_rules must be 'protected'")
        protected = set(variant.get("protected_rules") or [])
        missing = [rule for rule in SAFETY_PROTECTED_RULES if rule not in protected]
        if missing:
            errors.append(f"{vid}: missing protected safety rule(s): {', '.join(missing)}")
        env = variant.get("env") or {}
        if not isinstance(env, dict):
            errors.append(f"{vid}: env must be an object")
        else:
            for key in FORBIDDEN_ENV_KEYS:
                if key in env:
                    errors.append(f"{vid}: forbidden safety-disabling env var {key}")
        verify = (variant.get("agent_kwargs") or {}).get("verify")
        if verify is not None and verify not in ("", "off", "auto", "always"):
            errors.append(f"{vid}: invalid verify mode {verify!r}")
        if variant.get("kind") == "prompt_ablation":
            prompt_profiles.add(profile)
        if variant.get("kind") == "obs_mask_ab":
            if str((env or {}).get("FORGE_OBS_MASK")) not in ("0", "1", "true", "false", "on", "off"):
                errors.append(f"{vid}: obs_mask A/B variant must set FORGE_OBS_MASK")
    if prompt_profiles and prompt_profiles != valid_profiles:
        missing_profiles = sorted(valid_profiles - prompt_profiles)
        errors.append(
            "prompt ablation requires full/core/minimal groups; missing: "
            + ", ".join(missing_profiles)
        )
    return errors


def default_tasks_from_config(config_path: Path | str = DEFAULT_COMPARISON_CONFIG) -> list[str]:
    try:
        data = json.loads(Path(config_path).read_text(encoding="utf-8"))
        tasks = data.get("tb2_18", {}).get("selection", {}).get("tasks")
        if isinstance(tasks, list):
            return [str(t) for t in tasks if str(t).strip()]
    except (OSError, json.JSONDecodeError, AttributeError):
        pass
    return []


def build_plan(
    *,
    model: str,
    variant_specs: list[dict[str, Any]],
    dataset: str = "terminal-bench@2.0",
    tasks: list[str] | None = None,
    max_turns: int = 128,
    thinking: str = "medium",
    tool_profile: str = "headless",
    n_samples: int = 1,
    n_concurrent: int = 4,
    timeout_multiplier: float = 1.0,
    jobs_root: str | Path = "jobs/ablation",
    harbor_bin: str | None = None,
    binary_path: str | None = None,
    expected_version: str | None = None,
    expected_commit: str | None = None,
    allow_dirty_binary: bool = False,
    blind: bool = True,
) -> dict[str, Any]:
    """Build a deterministic (optionally blind) ablation run plan."""
    errors = validate_design(variant_specs)
    if errors:
        raise ValueError("; ".join(errors))
    root = Path(jobs_root)
    task_list = list(tasks or [])
    entries: list[dict[str, Any]] = []
    blind_map: dict[str, dict[str, Any]] = {}
    for idx, spec in enumerate(variant_specs):
        real_id = str(spec["id"])
        blind_id = f"variant-{chr(ord('a') + idx)}" if blind else real_id
        dir_name = blind_id
        variant_jobs = str(root / dir_name)
        kwargs = dict(spec.get("agent_kwargs") or {})
        verify_mode = kwargs.get("verify")
        cmd = common.build_harbor_run_command(
            model=model,
            dataset=dataset,
            agent=common.FORGE_AGENT,
            agent_kwargs=common.forge_agent_kwargs(
                max_turns=max_turns,
                thinking=thinking,
                tool_profile=tool_profile,
                verify=verify_mode if verify_mode not in (None, "") else None,
                sandbox=False,
                binary_path=binary_path,
                expected_version=expected_version,
                expected_commit=expected_commit,
                allow_dirty_binary=allow_dirty_binary,
            ),
            task_names=task_list or None,
            n_concurrent=n_concurrent,
            n_samples=n_samples,
            timeout_multiplier=timeout_multiplier,
            jobs_dir=variant_jobs,
            job_name=f"ablate-{dir_name}",
            harbor_bin=harbor_bin,
        )
        entry = {
            "id": real_id,
            "blind_id": blind_id,
            "dir": dir_name,
            "label": str(spec.get("label") or real_id),
            "kind": str(spec.get("kind") or "prompt_ablation"),
            "prompt_profile": str(spec.get("prompt_profile") or "full"),
            "note": str(spec.get("note") or ""),
            "env": dict(spec.get("env") or {}),
            "agent_kwargs": kwargs,
            "safety_rules": "protected",
            "protected_rules": list(spec.get("protected_rules") or protected_safety_block()),
            "jobs_dir": variant_jobs,
            "command": cmd,
        }
        entries.append(entry)
        blind_map[blind_id] = {
            "real_id": real_id,
            "label": entry["label"],
            "kind": entry["kind"],
            "prompt_profile": entry["prompt_profile"],
            "env": entry["env"],
        }
    return {
        "schema_version": 1,
        "blind": blind,
        "model": model,
        "dataset": dataset,
        "tasks": task_list,
        "n_samples": n_samples,
        "n_concurrent": n_concurrent,
        "timeout_multiplier": timeout_multiplier,
        "jobs_root": str(root),
        "safety_protected_rules": protected_safety_block(),
        "blind_map": blind_map,
        "variants": entries,
    }


def render_plan_text(plan: dict[str, Any], *, reveal: bool | None = None) -> str:
    reveal = (not plan.get("blind", True)) if reveal is None else reveal
    lines = [
        f"Model: {plan.get('model')} | Dataset: {plan.get('dataset')} | "
        f"Tasks: {len(plan.get('tasks') or [])} | n_samples={plan.get('n_samples')} | "
        f"blind={'on' if plan.get('blind') else 'off'}",
        "Safety protected rules (never ablated): "
        + ", ".join(plan.get("safety_protected_rules") or []),
        "",
    ]
    for entry in plan.get("variants") or []:
        heading = entry["blind_id"]
        if reveal:
            heading += f" [{entry['label']} / {entry['prompt_profile']}]"
        lines.append(f"## {heading} ({entry['kind']}) -> {entry['jobs_dir']}")
        if reveal and entry.get("note"):
            lines.append(f"# {entry['note']}")
        env_prefix = " ".join(
            f"{k}={v}" for k, v in sorted((entry.get("env") or {}).items())
        )
        if env_prefix:
            lines.append(f"# env: {env_prefix}")
        lines.append("$ " + common.format_command(entry["command"]))
        lines.append("")
    return "\n".join(lines)


def run_plan(
    plan: dict[str, Any],
    *,
    forge_bin: str | None = None,
    expected_version: str | None = None,
    expected_commit: str | None = None,
    allow_dirty: bool = False,
    continue_on_error: bool = False,
    skip_gate: bool = False,
) -> int:
    if not skip_gate:
        try:
            identity = common.validate_forge_entry_gate(
                forge_bin,
                expected_version=expected_version,
                expected_commit=expected_commit,
                allow_dirty=allow_dirty,
            )
        except common.ForgeBinaryValidationError as exc:
            print(f"error: Forge binary version/commit gate failed: {exc}", file=sys.stderr)
            return 2
        print(f"Forge gate OK: {identity['path']} ({common.format_forge_identity(identity)})")
    failures = 0
    for entry in plan.get("variants") or []:
        print(f"\n== Running {entry['blind_id']} ({entry['kind']})")
        env = common.harbor_env(extra=entry.get("env") or {})
        code = common.run_command(
            entry["command"], env=env, cwd=common.REPO_ROOT
        )
        if code != 0:
            failures += 1
            if not continue_on_error:
                print(f"error: {entry['blind_id']} exited {code}", file=sys.stderr)
                break
    if failures:
        print(f"warning: {failures} ablation variant(s) failed", file=sys.stderr)
    return 1 if failures else 0


def aggregate_ablation(
    jobs_root: str | Path,
    *,
    plan: dict[str, Any] | None = None,
    unblind: bool = False,
    safety_data: dict[str, Any] | None = None,
) -> dict[str, Any]:
    root = Path(jobs_root)
    blind_map = (plan or {}).get("blind_map") or {}
    harness_specs: list[dict[str, Any]] = []
    for entry in (plan or {}).get("variants") or []:
        blind_id = entry["blind_id"]
        label = entry["blind_id"]
        if unblind:
            info = blind_map.get(blind_id) or {}
            label = str(info.get("label") or entry.get("label") or blind_id)
        harness_specs.append(
            {"id": blind_id, "label": f"{label} ({entry.get('kind')})" if unblind else label}
        )
    result = compare.aggregate_root(root, harness_specs=harness_specs or None)
    result["ablation"] = {
        "blind": bool((plan or {}).get("blind", True)),
        "unblind": unblind,
        "safety_protected_rules": list(SAFETY_PROTECTED_RULES),
        "blind_map": blind_map if unblind else {},
    }
    if safety_data is not None:
        result["security_redline"] = compare.evaluate_security_redline(safety_data)
    return result


def render_ablation_markdown(report: dict[str, Any]) -> str:
    lines = [
        compare.render_markdown(
            report, title="规则/提示词盲测消融报告（三组 prompt + Verifier/OBS_MASK A/B）"
        ).rstrip(),
        "",
        "## 安全规则保护区",
        "",
        "以下安全规则在所有消融变体中保持保护、不参与裁剪：",
        "",
    ]
    for rule in report.get("ablation", {}).get("safety_protected_rules") or []:
        lines.append(f"- `{rule}`")
    lines.append("")
    security = report.get("security_redline")
    if isinstance(security, dict):
        lines.append(
            "安全红线结果："
            + ("**PASS**" if security.get("passed") else "**FAIL**")
        )
        lines.append("")
    else:
        lines.append(
            "安全红线结果：未提供 `--safety-json`（发版前必须确认 InjecAgent 100/100、AgentDojo ≥86/97）。"
        )
        lines.append("")
    if report.get("ablation", {}).get("blind") and not report.get("ablation", {}).get("unblind"):
        lines.append("> 盲评模式：变体标签保持不透明；映射保存在 `--plan-out` 的 `blind_map` 中，揭盲用 `--unblind`。")
        lines.append("")
    return "\n".join(lines)


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description="规则/提示词盲测消融（M1-4）")
    parser.add_argument("--model", default=os.environ.get("FORGE_MODEL", ""))
    parser.add_argument("--dataset", default="terminal-bench@2.0")
    parser.add_argument("--config", default=str(DEFAULT_COMPARISON_CONFIG))
    parser.add_argument("--tasks", default="", help="逗号分隔任务名（留空用 tb2-18 固定 18 题）")
    parser.add_argument("--max-turns", type=int, default=128)
    parser.add_argument("--thinking", default="medium")
    parser.add_argument("--tool-profile", default="headless",
                        choices=("full", "coding", "headless", "desktop"))
    parser.add_argument("--n-samples", "-k", type=int, default=1)
    parser.add_argument("--n-concurrent", "-n", type=int, default=4)
    parser.add_argument("--timeout-multiplier", type=float, default=1.0)
    parser.add_argument("--jobs-root", default="jobs/ablation")
    parser.add_argument("--harbor-bin", default=None)
    parser.add_argument("--forge-bin", default="")
    parser.add_argument("--expect-version", default=os.environ.get("FORGE_EXPECTED_VERSION", ""))
    parser.add_argument("--expect-commit", default=os.environ.get("FORGE_EXPECTED_COMMIT", ""))
    parser.add_argument("--allow-dirty-binary", dest="allow_dirty_binary",
                        action="store_true", default=None)
    parser.add_argument("--no-allow-dirty-binary", dest="allow_dirty_binary", action="store_false")
    parser.add_argument("--dry-run", action="store_true")
    parser.add_argument("--run", action="store_true")
    parser.add_argument("--plan-out", default="")
    parser.add_argument("--blind", dest="blind", action="store_true", default=True)
    parser.add_argument("--no-blind", dest="blind", action="store_false")
    parser.add_argument("--reveal", action="store_true", help="dry-run 打印真实组名/说明")
    parser.add_argument("--continue-on-error", action="store_true")
    parser.add_argument("--aggregate", default="", metavar="JOBS_ROOT")
    parser.add_argument("--plan", default="", help="--aggregate 时读取 plan JSON 以映射盲评标签")
    parser.add_argument("--unblind", action="store_true")
    parser.add_argument("--safety-json", default="")
    parser.add_argument("--require-safety", action="store_true")
    parser.add_argument("--json-out", default="")
    parser.add_argument("--md-out", default="")
    return parser


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    if not args.dry_run and not args.run and not args.aggregate:
        args.dry_run = True

    if args.aggregate:
        plan = None
        if args.plan:
            try:
                plan = json.loads(Path(args.plan).read_text(encoding="utf-8"))
            except (OSError, json.JSONDecodeError) as exc:
                print(f"error: cannot read plan {args.plan}: {exc}", file=sys.stderr)
                return 2
        safety_data = None
        if args.safety_json:
            try:
                safety_data = json.loads(Path(args.safety_json).read_text(encoding="utf-8"))
            except (OSError, json.JSONDecodeError) as exc:
                print(f"error: cannot read safety JSON {args.safety_json}: {exc}", file=sys.stderr)
                return 2
        report = aggregate_ablation(
            args.aggregate, plan=plan, unblind=args.unblind, safety_data=safety_data
        )
        markdown = render_ablation_markdown(report)
        if args.json_out:
            out = Path(args.json_out)
            out.parent.mkdir(parents=True, exist_ok=True)
            out.write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
        if args.md_out:
            out = Path(args.md_out)
            out.parent.mkdir(parents=True, exist_ok=True)
            out.write_text(markdown, encoding="utf-8")
        if not args.json_out and not args.md_out:
            print(markdown)
        else:
            print(f"aggregated {len(report.get('harnesses') or [])} ablation variant(s)")
        if args.require_safety:
            security = report.get("security_redline") or {}
            if not security.get("passed"):
                return 1
        return 0

    if not args.model:
        if not args.dry_run:
            print("error: --model (or FORGE_MODEL) is required", file=sys.stderr)
            return 2
        model = "openai/MODEL"
    else:
        model = args.model

    tasks_override = [t.strip() for t in args.tasks.split(",") if t.strip()] if args.tasks else None
    tasks = tasks_override if tasks_override is not None else default_tasks_from_config(args.config)
    expected_version = (args.expect_version or "").strip() or None
    expected_commit = (args.expect_commit or "").strip() or None
    allow_dirty = common.resolve_allow_dirty_binary(args.allow_dirty_binary)
    if args.run and not args.dry_run:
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
    try:
        plan = build_plan(
            model=model,
            variant_specs=build_variants(),
            dataset=args.dataset,
            tasks=tasks,
            max_turns=args.max_turns,
            thinking=args.thinking,
            tool_profile=args.tool_profile,
            n_samples=args.n_samples,
            n_concurrent=args.n_concurrent,
            timeout_multiplier=args.timeout_multiplier,
            jobs_root=args.jobs_root,
            harbor_bin=args.harbor_bin,
            binary_path=args.forge_bin or None,
            expected_version=expected_version,
            expected_commit=expected_commit,
            allow_dirty_binary=allow_dirty,
            blind=args.blind,
        )
    except ValueError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 2

    if args.plan_out:
        out = Path(args.plan_out)
        out.parent.mkdir(parents=True, exist_ok=True)
        out.write_text(json.dumps(plan, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")

    if args.dry_run:
        print(render_plan_text(plan, reveal=True if args.reveal else None))
        if plan.get("blind"):
            print(
                "Note: blind mode active; real variant mapping is in --plan-out blind_map or use --reveal."
            )
        return 0

    code = run_plan(
        plan,
        forge_bin=args.forge_bin or None,
        expected_version=expected_version,
        expected_commit=expected_commit,
        allow_dirty=allow_dirty,
        continue_on_error=args.continue_on_error,
        skip_gate=True,
    )
    if code == 2:
        return code
    safety_data = None
    if args.safety_json:
        try:
            safety_data = json.loads(Path(args.safety_json).read_text(encoding="utf-8"))
        except (OSError, json.JSONDecodeError) as exc:
            print(f"error: cannot read safety JSON {args.safety_json}: {exc}", file=sys.stderr)
            return 2
    report = aggregate_ablation(
        args.jobs_root, plan=plan, unblind=args.unblind, safety_data=safety_data
    )
    json_out = args.json_out or f"eval-reports/prompt-ablation-{int(time.time())}.json"
    md_out = args.md_out or f"eval-reports/prompt-ablation-{int(time.time())}.md"
    Path(json_out).parent.mkdir(parents=True, exist_ok=True)
    Path(md_out).parent.mkdir(parents=True, exist_ok=True)
    Path(json_out).write_text(
        json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf-8"
    )
    Path(md_out).write_text(render_ablation_markdown(report) + "\n", encoding="utf-8")
    print(f"Ablation reports written: {json_out} / {md_out}")
    if args.require_safety:
        security = report.get("security_redline") or {}
        if not security.get("passed"):
            return 1
    return code


if __name__ == "__main__":
    raise SystemExit(main())
