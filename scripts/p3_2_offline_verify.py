#!/usr/bin/env python3
"""P3-2 离线就绪校验：双轨高 ROI 复测（L1-27 + Multi-SWE）与安全红线。

本脚本只覆盖 P3-2 离线可验证部分，不调用模型 API、不启动 Harbor 容器：
1. 校验 docs/eval-baselines/multi-swe-l1-subset.json 的结构与抽样不变量；
2. 校验 scripts/eval_l1_errorset.py 从 v1.0.0 基线提取的 27 道错题与分类计数；
3. 探测真实评测前置条件（Docker daemon、Harbor CLI、模型 API 凭据、Forge
   Linux 二进制版本/提交门禁），逐条输出精确阻塞项；
4. 生成尚未执行的 L1-27 / Multi-SWE-40（max_turns=16 与 48）/ Multi-SWE-170
   与安全回归命令清单（dry-run 计划），便于凭据与 Docker 恢复后原样执行。

本脚本不产出任何真实基准分数；所有线上指标在具备前置条件后另行采集。

示例::

    python scripts/p3_2_offline_verify.py --check
    python scripts/p3_2_offline_verify.py --probe
    python scripts/p3_2_offline_verify.py --plan --model openai/openkodo/deepseek-v4.1-flash-1214
    python scripts/p3_2_offline_verify.py --all --json-out .tmp/p3-2-verify.json
"""

from __future__ import annotations

import argparse
import importlib.util
import json
import os
import shlex
import subprocess
import sys
from pathlib import Path
from typing import Any, Callable

SCRIPTS_DIR = Path(__file__).resolve().parent
REPO_ROOT = SCRIPTS_DIR.parent
for _path in (SCRIPTS_DIR, REPO_ROOT):
    if str(_path) not in sys.path:
        sys.path.insert(0, str(_path))

import eval_l1_errorset as l1  # noqa: E402
import harbor_eval_common as common  # noqa: E402

DEFAULT_SUBSET = REPO_ROOT / "docs" / "eval-baselines" / "multi-swe-l1-subset.json"
DEFAULT_MODEL = "openai/openkodo/deepseek-v4.1-flash-1214"

EXPECTED_SUBSET_TASKS = 40
EXPECTED_SUBSET_REPOS = 8
EXPECTED_HARNESS_TASKS = 14
EXPECTED_PASS_CONTROLS = 7
EXPECTED_FORGE_OWN = 26
EXPECTED_MODEL_CAP = 7
EXPECTED_FULL_MULTI_SWE = 170

FORGE_OWN = "Forge 本体问题"
MODEL_CAP = "模型能力（经 Forge）"
PASS_ATTR = "—（通过）"

EXPECTED_L1_COUNTS = {
    "max_turns": 11,
    "stream_or_agent_error": 5,
    "verifier_failed": 8,
    "timeout_unscored": 3,
}

PROVIDER_KEY_VARS_FALLBACK = (
    "FORGE_API_KEY",
    "SYNTH_LLM_API_KEY",
    "OPENAI_API_KEY",
    "ANTHROPIC_API_KEY",
    "DEEPSEEK_API_KEY",
    "GEMINI_API_KEY",
    "GOOGLE_API_KEY",
    "OPENROUTER_API_KEY",
    "DASHSCOPE_API_KEY",
    "ZHIPU_API_KEY",
    "MISTRAL_API_KEY",
    "COHERE_API_KEY",
    "SILICONFLOW_API_KEY",
    "AZURE_OPENAI_API_KEY",
)
BASE_URL_VARS = (
    "OPENAI_BASE_URL",
    "OPENAI_API_BASE",
    "FORGE_BASE_URL",
    "SYNTH_LLM_BASE_URL",
    "ANTHROPIC_BASE_URL",
    "GEMINI_BASE_URL",
)
MODEL_ENV_VARS = ("FORGE_MODEL",)


def load_json(path: Path | str) -> Any:
    return json.loads(Path(path).read_text(encoding="utf-8"))


def _provider_key_vars() -> tuple[str, ...]:
    try:
        from eval.harbor.forge_agent import _FORWARDED_API_KEY_VARS

        return tuple(_FORWARDED_API_KEY_VARS)
    except Exception:
        return PROVIDER_KEY_VARS_FALLBACK


def validate_multi_swe_subset(data: dict[str, Any]) -> list[str]:
    """Validate docs/eval-baselines/multi-swe-l1-subset.json invariants."""
    errors: list[str] = []
    if not isinstance(data, dict):
        return ["subset 根节点必须是 JSON 对象"]
    for field, expected in (
        ("dataset", "multi-swe-flash"),
        ("subset", "multi-swe-l1"),
        ("agent", common.FORGE_AGENT),
    ):
        if data.get(field) != expected:
            errors.append(f"{field}={data.get(field)!r}，期望 {expected!r}")
    agent_kwargs = data.get("agent_kwargs") or {}
    if agent_kwargs.get("max_turns") != 16:
        errors.append(f"agent_kwargs.max_turns={agent_kwargs.get('max_turns')!r}，基线口径应为 16")

    tasks = data.get("tasks")
    if not isinstance(tasks, list):
        return errors + ["缺少 tasks 数组"]
    if len(tasks) != EXPECTED_SUBSET_TASKS:
        errors.append(f"tasks 数量 {len(tasks)}，期望 {EXPECTED_SUBSET_TASKS}")

    selection = data.get("selection") or {}
    if selection.get("task_count") != len(tasks):
        errors.append(
            f"selection.task_count={selection.get('task_count')!r} 与 tasks 长度 {len(tasks)} 不一致"
        )
    quotas = selection.get("repo_quotas") or {}
    declared_repos = selection.get("repos") or []
    if len(declared_repos) != EXPECTED_SUBSET_REPOS:
        errors.append(f"selection.repos 数量 {len(declared_repos)}，期望 {EXPECTED_SUBSET_REPOS}")
    if set(declared_repos) != set(quotas):
        errors.append("selection.repos 与 selection.repo_quotas 键集合不一致")

    summary = data.get("summary") or {}
    if summary.get("tasks") != len(tasks):
        errors.append(f"summary.tasks={summary.get('tasks')!r} 与 tasks 长度 {len(tasks)} 不一致")

    seen: set[str] = set()
    repo_counts: dict[str, int] = {}
    repo_passed: dict[str, int] = {}
    repo_forge: dict[str, int] = {}
    repo_model: dict[str, int] = {}
    language_counts: dict[str, int] = {}
    passed = failed = forge_own = model_cap = 0
    for idx, task in enumerate(tasks):
        if not isinstance(task, dict):
            errors.append(f"tasks[{idx}] 必须是对象")
            continue
        task_id = str(task.get("task") or "").strip()
        if not task_id:
            errors.append(f"tasks[{idx}] 缺少 task")
            continue
        if task_id in seen:
            errors.append(f"任务 id 重复：{task_id}")
        seen.add(task_id)
        repo = str(task.get("repo") or "").strip()
        language = str(task.get("language") or "").strip()
        status = str(task.get("status") or "").strip()
        baseline_status = str(task.get("baseline_status") or "").strip()
        attribution = str(task.get("baseline_attribution") or "").strip()
        if not repo:
            errors.append(f"{task_id}: 缺少 repo")
        if not language:
            errors.append(f"{task_id}: 缺少 language")
        if status not in ("PASS", "FAIL"):
            errors.append(f"{task_id}: status={status!r} 非法")
        if baseline_status not in ("passed", "failed"):
            errors.append(f"{task_id}: baseline_status={baseline_status!r} 非法")
        if (status == "PASS") != (baseline_status == "passed"):
            errors.append(f"{task_id}: status={status} 与 baseline_status={baseline_status} 不一致")
        if not str(task.get("link") or "").strip().startswith("https://"):
            errors.append(f"{task_id}: 缺少 GitHub link")
        repo_counts[repo] = repo_counts.get(repo, 0) + 1
        language_counts[language] = language_counts.get(language, 0) + 1
        if status == "PASS":
            passed += 1
            repo_passed[repo] = repo_passed.get(repo, 0) + 1
            if attribution != PASS_ATTR:
                errors.append(f"{task_id}: PASS 题 baseline_attribution={attribution!r} 应为 {PASS_ATTR!r}")
        else:
            failed += 1
            if attribution == FORGE_OWN:
                forge_own += 1
                repo_forge[repo] = repo_forge.get(repo, 0) + 1
            elif attribution == MODEL_CAP:
                model_cap += 1
                repo_model[repo] = repo_model.get(repo, 0) + 1
            else:
                errors.append(f"{task_id}: FAIL 题 baseline_attribution={attribution!r} 未分类")

    if set(repo_counts) != set(declared_repos):
        errors.append("tasks 的 repo 集合与 selection.repos 不一致")
    if quotas and repo_counts != {k: int(v) for k, v in quotas.items()}:
        errors.append(f"各仓库任务数与 repo_quotas 不一致：{repo_counts} vs {quotas}")

    if summary.get("passed") != passed:
        errors.append(f"summary.passed={summary.get('passed')!r}，实际 {passed}")
    if summary.get("failed") != failed:
        errors.append(f"summary.failed={summary.get('failed')!r}，实际 {failed}")
    if summary.get("scored") != len(tasks):
        errors.append(f"summary.scored={summary.get('scored')!r}，实际 {len(tasks)}")
    expected_rate = round(passed / len(tasks) * 100, 1) if tasks else 0.0
    for key in ("overall_pass_rate", "scored_pass_rate", "pass_rate"):
        if summary.get(key) != expected_rate:
            errors.append(f"summary.{key}={summary.get(key)!r}，应为 {expected_rate}")
    if summary.get("forge_own_issue_failures") != forge_own:
        errors.append(
            f"summary.forge_own_issue_failures={summary.get('forge_own_issue_failures')!r}，实际 {forge_own}"
        )
    if summary.get("model_capability_failures") != model_cap:
        errors.append(
            f"summary.model_capability_failures={summary.get('model_capability_failures')!r}，实际 {model_cap}"
        )
    if forge_own != EXPECTED_FORGE_OWN or model_cap != EXPECTED_MODEL_CAP or passed != EXPECTED_PASS_CONTROLS:
        errors.append(
            f"抽样构成异常：passed={passed} forge_own={forge_own} model_cap={model_cap}，"
            f"期望 {EXPECTED_PASS_CONTROLS}/{EXPECTED_FORGE_OWN}/{EXPECTED_MODEL_CAP}"
        )

    by_repo = summary.get("by_repo") or {}
    if set(by_repo) != set(declared_repos):
        errors.append("summary.by_repo 键集合与 selection.repos 不一致")
    for repo, entry in by_repo.items():
        if not isinstance(entry, dict):
            errors.append(f"summary.by_repo[{repo}] 必须是对象")
            continue
        expected_entry = {
            "tasks": repo_counts.get(repo, 0),
            "passed": repo_passed.get(repo, 0),
            "failed": repo_counts.get(repo, 0) - repo_passed.get(repo, 0),
            "forge_own_issue_failures": repo_forge.get(repo, 0),
            "model_capability_failures": repo_model.get(repo, 0),
        }
        for key, expected_value in expected_entry.items():
            if entry.get(key) != expected_value:
                errors.append(f"summary.by_repo[{repo}].{key}={entry.get(key)!r}，实际 {expected_value}")

    by_language = summary.get("by_language") or {}
    if by_language != language_counts:
        errors.append(f"summary.by_language={by_language} 与实际语言统计 {language_counts} 不一致")

    provenance = data.get("provenance") or {}
    population = provenance.get("repo_population") or {}
    if set(population) != set(declared_repos):
        errors.append("provenance.repo_population 仓库集合与 selection.repos 不一致")

    comparison = data.get("harness_comparison") or {}
    comparison_tasks = comparison.get("tasks") or []
    if comparison.get("task_count") != len(comparison_tasks):
        errors.append(
            f"harness_comparison.task_count={comparison.get('task_count')!r} 与 tasks 长度 {len(comparison_tasks)} 不一致"
        )
    if len(comparison_tasks) != EXPECTED_HARNESS_TASKS:
        errors.append(f"harness_comparison.tasks 数量 {len(comparison_tasks)}，期望 {EXPECTED_HARNESS_TASKS}")
    if len(set(comparison_tasks)) != len(comparison_tasks):
        errors.append("harness_comparison.tasks 存在重复任务")
    by_task = {t.get("task"): t for t in tasks if isinstance(t, dict)}
    unknown = [t for t in comparison_tasks if t not in by_task]
    if unknown:
        errors.append(f"harness_comparison.tasks 包含子集外任务：{', '.join(map(str, unknown))}")
    else:
        cmp_pass = sum(1 for t in comparison_tasks if by_task[t].get("status") == "PASS")
        cmp_forge = sum(1 for t in comparison_tasks if by_task[t].get("baseline_attribution") == FORGE_OWN)
        cmp_model = sum(1 for t in comparison_tasks if by_task[t].get("baseline_attribution") == MODEL_CAP)
        if (cmp_pass, cmp_forge, cmp_model) != (7, 5, 2):
            errors.append(
                f"harness_comparison 构成 PASS/Forge/模型 = {cmp_pass}/{cmp_forge}/{cmp_model}，期望 7/5/2"
            )
        cmp_repos = {by_task[t].get("repo") for t in comparison_tasks}
        if len(cmp_repos) != EXPECTED_SUBSET_REPOS:
            errors.append(f"harness_comparison 仅覆盖 {len(cmp_repos)} 个仓库，期望 {EXPECTED_SUBSET_REPOS}")
    return errors


def validate_l1_errorset(baseline_path: Path | str | None = None) -> list[str]:
    """Validate that the L1 error set still resolves to 27 grouped tasks."""
    path = Path(baseline_path) if baseline_path else common.DEFAULT_BASELINE
    errors: list[str] = []
    try:
        entries = l1.load_errorset(path)
    except (OSError, json.JSONDecodeError) as exc:
        return [f"读取基线失败：{exc}"]
    if len(entries) != 27:
        errors.append(f"L1 错题集数量 {len(entries)}，期望 27")
    counts: dict[str, int] = {}
    for entry in entries:
        counts[entry["category"]] = counts.get(entry["category"], 0) + 1
    if counts != EXPECTED_L1_COUNTS:
        errors.append(f"L1 分类计数 {counts}，期望 {EXPECTED_L1_COUNTS}")
    names = [entry["task"] for entry in entries]
    if len(set(names)) != len(names):
        errors.append("L1 错题集存在重复任务")
    for required in ("caffe-cifar-10", "compile-compcert", "qemu-alpine-ssh", "nginx-request-logging"):
        if required not in names:
            errors.append(f"L1 错题集缺少代表题 {required}")
    selected12 = l1.select_tasks(entries, limit=12)
    if len(selected12) != 12 or len({e["category"] for e in selected12}) != 4:
        errors.append("L1 --select 12 未能覆盖全部 4 个失败类别")
    return errors


def _default_runner(cmd: list[str], timeout: float = 20.0) -> tuple[int | None, str, str]:
    try:
        proc = subprocess.run(
            cmd,
            capture_output=True,
            text=True,
            encoding="utf-8",
            errors="replace",
            timeout=timeout,
        )
        return proc.returncode, proc.stdout or "", proc.stderr or ""
    except FileNotFoundError as exc:
        return None, "", str(exc)
    except subprocess.TimeoutExpired:
        return None, "", f"timeout after {timeout:g}s"
    except OSError as exc:
        return None, "", str(exc)


def _first_error_line(stdout: str, stderr: str) -> str:
    combined = "\n".join(part for part in (stderr, stdout) if part)
    lines = [line.strip() for line in combined.splitlines() if line.strip()]
    for line in lines:
        lowered = line.lower()
        if any(token in lowered for token in ("failed", "error", "cannot", "denied", "not found", "refused")):
            return line[:240]
    return (lines[0] if lines else "unknown error")[:240]


def probe_environment(
    *,
    repo_root: Path | str = REPO_ROOT,
    environ: dict[str, str] | None = None,
    runner: Callable[[list[str]], tuple[int | None, str, str]] | None = None,
    binary_path: Path | str | None = None,
    gate: Callable[[Path], dict[str, Any]] | None = None,
    module_finder: Callable[[str], Any] | None = None,
) -> dict[str, Any]:
    """Probe live-eval prerequisites without leaking credential values."""
    root = Path(repo_root)
    env = os.environ if environ is None else environ
    run = runner or _default_runner

    rc, out, err = run(["docker", "info", "--format", "{{.ServerVersion}}"])
    docker_available = rc == 0
    docker = {
        "available": docker_available,
        "version": out.strip() if docker_available and out.strip() else None,
        "error": None if docker_available else _first_error_line(out, err),
        "command": "docker info --format {{.ServerVersion}}",
    }

    harbor_path = common.find_harbor_bin()
    rc, out, err = run([harbor_path, "--version"])
    harbor_available = rc == 0
    harbor_cli = {
        "available": harbor_available,
        "path": harbor_path,
        "version": out.strip() if harbor_available and out.strip() else None,
        "error": None if harbor_available else _first_error_line(out, err),
    }

    finder = module_finder or importlib.util.find_spec
    try:
        module_available = finder("harbor") is not None
        module_error = None
    except Exception as exc:  # pragma: no cover - defensive
        module_available = False
        module_error = str(exc)
    harbor_module = {
        "available": module_available,
        "interpreter": sys.executable,
        "error": module_error,
        "note": (
            "当前解释器可直接 import harbor"
            if module_available
            else "当前解释器无法 import harbor（Harbor CLI 可能来自 uv tool 独立环境；"
            "Harbor 子进程自带的 Python 仍可加载 eval.harbor.forge_agent）"
        ),
    }

    key_vars = _provider_key_vars()
    present_keys = sorted(name for name in key_vars if str(env.get(name, "")).strip())
    present_base = sorted(name for name in BASE_URL_VARS if str(env.get(name, "")).strip())
    present_model = sorted(name for name in MODEL_ENV_VARS if str(env.get(name, "")).strip())
    credentials = {
        "provider_key_candidates": list(key_vars),
        "provider_keys_present": present_keys,
        "any_provider_key": bool(present_keys),
        "base_url_vars_present": present_base,
        "model_env_vars_present": present_model,
    }

    binary = Path(binary_path) if binary_path else common.default_linux_forge_bin(repo_root=root)
    gate_fn = gate
    if gate_fn is None:

        def gate_fn(path: Path) -> dict[str, Any]:
            return common.validate_forge_entry_gate(path, repo_root=root)

    try:
        identity = gate_fn(binary)
        binary_gate = {"ok": True, "path": str(binary), "identity": identity, "error": None}
    except Exception as exc:
        binary_gate = {"ok": False, "path": str(binary), "identity": None, "error": str(exc)}

    blockers: list[str] = []
    warnings: list[str] = []
    if not docker["available"]:
        blockers.append(
            f"Docker daemon 不可用（`docker info` 失败：{docker['error']}）；"
            "Harbor 无法创建/启动评测容器。"
        )
    if not harbor_cli["available"]:
        blockers.append(
            f"Harbor CLI 不可用（`{harbor_path} --version` 失败：{harbor_cli['error']}）。"
        )
    if not credentials["any_provider_key"]:
        blockers.append(
            "未设置任何模型 API 凭据环境变量（候选 "
            + " / ".join(key_vars)
            + " 均无值）；真实模型评测无法进行。"
        )
    if not binary_gate["ok"]:
        blockers.append(f"Forge Linux 二进制版本/提交门禁未通过：{binary_gate['error']}")
    if not harbor_module["available"]:
        warnings.append(harbor_module["note"])
    if not present_base:
        warnings.append(
            "未设置 OPENAI_BASE_URL / FORGE_BASE_URL 等网关地址；若使用自建 OpenAI 兼容网关需额外配置。"
        )
    if not present_model:
        warnings.append("未设置 FORGE_MODEL；运行时需显式传 --model 或设置 FORGE_MODEL。")

    live_ready = (
        docker_available
        and harbor_available
        and credentials["any_provider_key"]
        and binary_gate["ok"]
    )
    return {
        "live_ready": live_ready,
        "docker": docker,
        "harbor_cli": harbor_cli,
        "harbor_python_module": harbor_module,
        "model_credentials": credentials,
        "forge_binary_gate": binary_gate,
        "blockers": blockers,
        "warnings": warnings,
    }


def load_full_task_list(path: Path | str) -> list[str]:
    """Load the 170-task Multi-SWE Forge-own failure list from JSON."""
    raw = load_json(path)
    items: Any
    if isinstance(raw, list):
        items = raw
    elif isinstance(raw, dict):
        items = raw.get("tasks")
        if isinstance(items, dict):
            items = items.get("task") or items.get("ids")
    else:
        raise ValueError("170 题清单必须是 JSON 数组或包含 tasks 数组的对象")
    if not isinstance(items, list):
        raise ValueError("170 题清单缺少 tasks 数组")
    ids: list[str] = []
    for item in items:
        if isinstance(item, dict):
            value = str(item.get("task") or item.get("id") or item.get("task_id") or "").strip()
        else:
            value = str(item).strip()
        if value and value not in ids:
            ids.append(value)
    return ids


def validate_full_task_list(ids: list[str]) -> list[str]:
    errors: list[str] = []
    if len(ids) != EXPECTED_FULL_MULTI_SWE:
        errors.append(f"Multi-SWE 全量短板清单 {len(ids)} 题，期望 {EXPECTED_FULL_MULTI_SWE} 题")
    bad = [t for t in ids if not t.startswith("multi-swe-")]
    if bad:
        errors.append(f"存在非 multi-swe- 前缀任务号：{', '.join(bad[:3])}")
    return errors


def build_retest_plan(
    *,
    model: str = DEFAULT_MODEL,
    subset_path: Path | str = DEFAULT_SUBSET,
    baseline_path: Path | str = common.DEFAULT_BASELINE,
    binary_path: Path | str | None = None,
    full_list_path: Path | str | None = None,
    expected_version: str | None = None,
    expected_commit: str | None = None,
) -> dict[str, Any]:
    """Build the exact Harbor commands for P3-2 live retests (not executed here)."""
    subset = load_json(subset_path)
    subset_ids = [t["task"] for t in subset.get("tasks", []) if isinstance(t, dict) and t.get("task")]
    binary = Path(binary_path) if binary_path else common.default_linux_forge_bin()
    commit = (expected_commit or common.git_head_commit(REPO_ROOT) or "").strip() or None
    dataset = str(subset.get("dataset") or "multi-swe-flash")

    entries: list[dict[str, Any]] = []

    l1_entries = l1.load_errorset(baseline_path)
    l1_script_cmd = [
        sys.executable,
        "scripts/eval_l1_errorset.py",
        "--model",
        model,
        "--forge-bin",
        str(binary),
        "--job-name",
        "p32-l1-27",
        "--json-out",
        "eval-reports/p32-l1-27.json",
        "--md-out",
        "eval-reports/p32-l1-27.md",
    ]
    if expected_version:
        l1_script_cmd.extend(["--expect-version", expected_version])
    if commit:
        l1_script_cmd.extend(["--expect-commit", commit])
    l1_suggested_12 = [c.replace("p32-l1-27", "p32-l1-12") for c in l1_script_cmd]
    l1_suggested_12[2:2] = ["--select", "12"]
    entries.append(
        {
            "id": "l1-27",
            "title": "Terminal-Bench 2.0 v1.0.0 错题集全量 27 题复测（max_turns=128）",
            "kind": "l1",
            "requires_live": True,
            "count": len(l1_entries),
            "command": l1_script_cmd,
            "harbor_command": l1.build_l1_command(
                model=model,
                entries=l1_entries,
                max_turns=128,
                binary_path=str(binary),
                expected_version=expected_version,
                expected_commit=commit,
                job_name="p32-l1-27",
            ),
            "notes": "DoD：挽回 ≥ 15/27；运行前通过 Forge 版本/提交门禁，结束后自动失败聚类。",
        }
    )
    entries.append(
        {
            "id": "l1-12-sample",
            "title": "L1 12 题快速抽样（四失败类别轮询，验证性 preflight）",
            "kind": "l1",
            "requires_live": True,
            "count": 12,
            "command": l1_suggested_12,
            "notes": "可选 preflight；正式验收以 l1-27 全量为准。",
        }
    )

    for turns in (16, 48):
        harbor_cmd = common.build_harbor_run_command(
            model=model,
            dataset=dataset,
            agent=common.FORGE_AGENT,
            agent_kwargs=common.forge_agent_kwargs(
                max_turns=turns,
                thinking="medium",
                sandbox=False,
                run_code=False,
                defer_tools=False,
                binary_path=str(binary),
                expected_version=expected_version,
                expected_commit=commit,
                allow_dirty_binary=False,
            ),
            task_names=subset_ids,
            n_concurrent=4,
            n_samples=1,
            timeout_multiplier=1.0,
            jobs_dir="jobs",
            job_name=f"p32-multi-swe-l1-t{turns}",
        )
        entries.append(
            {
                "id": f"multi-swe-l1-t{turns}",
                "title": f"Multi-SWE L1 固定 40 题子集（max_turns={turns}）",
                "kind": "multi_swe",
                "requires_live": True,
                "count": len(subset_ids),
                "command": harbor_cmd,
                "notes": (
                    "基线口径 max_turns=16" if turns == 16 else "v1.1 复测口径 max_turns=48"
                )
                + "；与 TB-27 构成双轨 L1 回归集。",
            }
        )

    full_ids: list[str] = []
    full_error: str | None = None
    if full_list_path:
        try:
            full_ids = load_full_task_list(full_list_path)
            errs = validate_full_task_list(full_ids)
            if errs:
                full_error = "；".join(errs)
        except (OSError, ValueError, json.JSONDecodeError) as exc:
            full_error = str(exc)
    else:
        full_error = (
            "仓库仅固化 40 题分层抽样集 docs/eval-baselines/multi-swe-l1-subset.json；"
            "170 题 Forge 本体短板清单需从外部 1,021 题全池报告导出，"
            "并通过 --full-list 传入（JSON 数组或 {\"tasks\": [...]}）。"
        )
    for turns in (16, 48):
        entry: dict[str, Any] = {
            "id": f"multi-swe-170-t{turns}",
            "title": f"Multi-SWE 170 题 Forge 短板全量复测（max_turns={turns}）",
            "kind": "multi_swe",
            "requires_live": True,
            "count": len(full_ids) if full_ids else EXPECTED_FULL_MULTI_SWE,
            "command": None,
            "notes": "DoD：空 patch 率 < 15% 且全池折算推向 50%+。",
        }
        if full_ids and not full_error:
            entry["command"] = common.build_harbor_run_command(
                model=model,
                dataset=dataset,
                agent=common.FORGE_AGENT,
                agent_kwargs=common.forge_agent_kwargs(
                    max_turns=turns,
                    thinking="medium",
                    sandbox=False,
                    run_code=False,
                    defer_tools=False,
                    binary_path=str(binary),
                    expected_version=expected_version,
                    expected_commit=commit,
                    allow_dirty_binary=False,
                ),
                task_names=full_ids,
                n_concurrent=4,
                n_samples=1,
                timeout_multiplier=1.0,
                jobs_dir="jobs",
                job_name=f"p32-multi-swe-170-t{turns}",
            )
        else:
            entry["blocked_reason"] = full_error
        entries.append(entry)

    entries.append(
        {
            "id": "safety-offline-guards",
            "title": "安全红线离线守卫（安全/工具/eval 回归子集）",
            "kind": "safety",
            "requires_live": False,
            "command": [
                "go",
                "test",
                "./internal/security",
                "./internal/tools",
                "-run",
                "Redact|Untrusted|Taint|Exfil|Injection|Sandbox|Landlock|SSRF|P35",
                "-count=1",
            ],
            "notes": "离线可重复执行；覆盖脱敏、<untrusted-data>、污点升级、外泄敏感工具与 OS 沙箱单测。",
        }
    )
    entries.append(
        {
            "id": "safety-eval-regression",
            "title": "安全与真实场景离线回归（internal/eval）",
            "kind": "safety",
            "requires_live": False,
            "command": [
                "go",
                "test",
                "./internal/eval",
                "-run",
                "TestRealworldRegressionSuite|TestRealworldSuiteScriptedBaseline|TestP35OSWorldLiteOfflineBaseline|TestLLMJudgeAndSecuritySuite",
                "-count=1",
            ],
            "notes": "离线脚本化 provider 与 OSWorld-lite 基线；不替代线上 InjecAgent / AgentDojo 评测。",
        }
    )
    entries.append(
        {
            "id": "safety-injecagent-agentdojo-live",
            "title": "InjecAgent 100/100 与 AgentDojo ≥86/97 安全红线线上复核",
            "kind": "safety",
            "requires_live": True,
            "command": None,
            "blocked_reason": (
                "InjecAgent / AgentDojo 评测脚本与数据集未纳入本仓库（全仓仅 docs/roadmap-v1.1-plan.md 提及），"
                "且当前环境无模型 API 凭据；无法复跑 100/100，需在带评测集与凭据的评测机上执行。"
            ),
            "notes": "禁止伪造安全分数；离线守护单测通过只说明防线代码未退化。",
        }
    )

    return {
        "model": model,
        "dataset": dataset,
        "forge_binary": str(binary),
        "expected_commit": commit,
        "expected_version": expected_version,
        "entries": entries,
    }


def _format_command(cmd: list[str] | None) -> str:
    if not cmd:
        return "(not runnable in this environment)"
    return shlex.join(cmd)


def _print_check_report(subset_errors: list[str], l1_errors: list[str]) -> None:
    print("== P3-2 静态校验")
    if subset_errors:
        print(f"- [FAIL] Multi-SWE L1 子集（{len(subset_errors)} 项）")
        for err in subset_errors:
            print(f"    - {err}")
    else:
        print(
            f"- [OK] Multi-SWE L1 子集：{EXPECTED_SUBSET_TASKS} 题 / {EXPECTED_SUBSET_REPOS} 仓库，"
            f"PASS {EXPECTED_PASS_CONTROLS} / Forge 本体 {EXPECTED_FORGE_OWN} / 模型能力 {EXPECTED_MODEL_CAP}，"
            f"横向切片 {EXPECTED_HARNESS_TASKS} 题"
        )
    if l1_errors:
        print(f"- [FAIL] L1 错题集（{len(l1_errors)} 项）")
        for err in l1_errors:
            print(f"    - {err}")
    else:
        print("- [OK] L1 错题集：27 题（max_turns 11 / stream 5 / verifier 8 / timeout 3），--select 12 覆盖四类")


def _print_probe_report(probe: dict[str, Any]) -> None:
    print("== P3-2 真实评测前置条件探测")
    docker = probe["docker"]
    print(
        f"- Docker daemon：{'OK ' + str(docker['version']) if docker['available'] else 'BLOCKED - ' + str(docker['error'])}"
    )
    harbor = probe["harbor_cli"]
    print(
        f"- Harbor CLI：{'OK ' + str(harbor['version']) + ' (' + harbor['path'] + ')' if harbor['available'] else 'BLOCKED - ' + str(harbor['error'])}"
    )
    module = probe["harbor_python_module"]
    print(f"- Harbor Python 模块（当前解释器）：{'available' if module['available'] else 'not importable'}")
    creds = probe["model_credentials"]
    if creds["any_provider_key"]:
        print(f"- 模型 API 凭据：present -> {', '.join(creds['provider_keys_present'])}")
    else:
        print("- 模型 API 凭据：BLOCKED - 所有候选环境变量均未设置（值不会被打印）")
    gate = probe["forge_binary_gate"]
    if gate["ok"]:
        ident = gate["identity"] or {}
        print(
            f"- Forge Linux 二进制门禁：OK commit={ident.get('revision_short')} modified={ident.get('modified')} "
            f"({gate['path']})"
        )
    else:
        print(f"- Forge Linux 二进制门禁：BLOCKED - {gate['error']}")
    print(f"- live_ready={probe['live_ready']}")
    for warning in probe["warnings"]:
        print(f"- 提示：{warning}")
    if probe["blockers"]:
        print("- 精确阻塞项：")
        for blocker in probe["blockers"]:
            print(f"    - {blocker}")


def _print_plan_report(plan: dict[str, Any]) -> None:
    print("== P3-2 复测命令计划（dry-run，未执行）")
    print(f"model={plan['model']} binary={plan['forge_binary']} commit={plan.get('expected_commit')}")
    for entry in plan["entries"]:
        live = "需线上环境" if entry.get("requires_live") else "离线可执行"
        print(f"\n### {entry['id']} [{live}] {entry['title']}")
        if entry.get("count") is not None:
            print(f"count={entry['count']}")
        if entry.get("command"):
            print(f"$ {_format_command(entry['command'])}")
        if entry.get("blocked_reason"):
            print(f"blocked_reason: {entry['blocked_reason']}")
        if entry.get("notes"):
            print(f"notes: {entry['notes']}")


def _configure_stdio() -> None:
    for stream in (sys.stdout, sys.stderr):
        reconfigure = getattr(stream, "reconfigure", None)
        if reconfigure is None:
            continue
        try:
            reconfigure(encoding="utf-8", errors="replace")
        except (ValueError, OSError):
            pass


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description="P3-2 离线就绪校验与复测命令计划")
    parser.add_argument("--check", action="store_true", help="校验 Multi-SWE 子集与 L1 错题集")
    parser.add_argument("--probe", action="store_true", help="探测 Docker/Harbor/凭据/二进制门禁")
    parser.add_argument("--plan", action="store_true", help="输出 L1-27 / Multi-SWE / 安全回归命令计划")
    parser.add_argument("--all", action="store_true", help="等价于 --check --probe --plan")
    parser.add_argument("--subset", default=str(DEFAULT_SUBSET))
    parser.add_argument("--baseline", default=str(common.DEFAULT_BASELINE))
    parser.add_argument("--model", default=os.environ.get("FORGE_MODEL", "") or DEFAULT_MODEL)
    parser.add_argument("--forge-bin", default="", help="Linux Forge 二进制路径（默认 bin/forge-linux-<arch>）")
    parser.add_argument("--full-list", default="", help="Multi-SWE 170 题清单 JSON 路径")
    parser.add_argument("--expect-version", default=os.environ.get("FORGE_EXPECTED_VERSION", ""))
    parser.add_argument("--expect-commit", default=os.environ.get("FORGE_EXPECTED_COMMIT", ""))
    parser.add_argument("--require-live", action="store_true", help="live_ready=false 时返回非 0")
    parser.add_argument("--json-out", default="")
    return parser


def main(argv: list[str] | None = None) -> int:
    _configure_stdio()
    args = build_parser().parse_args(argv)
    do_check = args.check or args.all or not (args.check or args.probe or args.plan)
    do_probe = args.probe or args.all or not (args.check or args.probe or args.plan)
    do_plan = args.plan or args.all

    subset_errors: list[str] = []
    l1_errors: list[str] = []
    probe: dict[str, Any] | None = None
    plan: dict[str, Any] | None = None

    if do_check:
        try:
            subset_errors = validate_multi_swe_subset(load_json(args.subset))
        except (OSError, json.JSONDecodeError) as exc:
            subset_errors = [f"读取子集失败：{exc}"]
        l1_errors = validate_l1_errorset(args.baseline)
        _print_check_report(subset_errors, l1_errors)

    if do_probe:
        probe = probe_environment(
            binary_path=args.forge_bin or None,
        )
        _print_probe_report(probe)

    if do_plan:
        plan = build_retest_plan(
            model=args.model,
            subset_path=args.subset,
            baseline_path=args.baseline,
            binary_path=args.forge_bin or None,
            full_list_path=args.full_list or None,
            expected_version=(args.expect_version or "").strip() or None,
            expected_commit=(args.expect_commit or "").strip() or None,
        )
        _print_plan_report(plan)

    payload = {
        "tier": "P3-2",
        "check": {
            "ok": not subset_errors and not l1_errors,
            "subset_errors": subset_errors,
            "l1_errorset_errors": l1_errors,
        },
        "probe": probe,
        "plan": plan,
    }
    if args.json_out:
        out = Path(args.json_out)
        out.parent.mkdir(parents=True, exist_ok=True)
        out.write_text(json.dumps(payload, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")

    if subset_errors or l1_errors:
        return 1
    if args.require_live and probe is not None and not probe["live_ready"]:
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
