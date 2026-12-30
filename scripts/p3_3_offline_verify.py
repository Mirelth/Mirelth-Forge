#!/usr/bin/env python3
"""P3-3 离线发版校验：v1.1.0 L2 全量 89 题基线的可离线验证部分。

本脚本不启动 Harbor、不调用模型 API，只验证 P3-3 中无需真实评测即可复核的
工程门禁：
1. 按 ``eval/harbor/build_linux_binary.sh`` 重编零 CGO 静态 Linux 二进制（可选
   ``--rebuild``），检查 ELF 静态链接与 Go 构建信息（GOOS/CGO_ENABLED/vcs）；
2. 通过 ``harbor_eval_common.validate_forge_entry_gate`` 校验嵌入式
   ``vcs.revision`` 与版本号门禁；
3. 校验 ``eval_l2_release.py`` 生成的 L2 发版命令：dataset、max_turns=128、
   ``1.0x`` 超时、``release-v1.1.0`` job 名、二进制与 commit 钉死、ForgeAgent
   默认 ``tool_profile=headless`` 与 ATIF 轨迹导出；
4. 探测 Docker / Harbor / 模型凭据，输出阻塞真实 89 题运行的精确原因；
5. 提供纯函数 ``evaluate_release_acceptance`` 作为 DoD 阈值判定器（≥80% 通过
   率、cache_tokens>0、费用较 v1.0.0 基线下降 ≥50% 且 ≤$10、ATIF 100%），
   离线阶段不伪造任何指标输入。

示例::

    python scripts/p3_3_offline_verify.py --verify
    python scripts/p3_3_offline_verify.py --verify --rebuild
    python scripts/p3_3_offline_verify.py --verify --expect-version 1.1.0 --json-out .tmp/p3-3.json
"""

from __future__ import annotations

import argparse
import inspect
import json
import os
import shlex
import shutil
import struct
import subprocess
import sys
import time
from pathlib import Path
from typing import Any, Callable

SCRIPTS_DIR = Path(__file__).resolve().parent
REPO_ROOT = SCRIPTS_DIR.parent
for _path in (SCRIPTS_DIR, REPO_ROOT):
    if str(_path) not in sys.path:
        sys.path.insert(0, str(_path))

import eval_l2_release as l2  # noqa: E402
import harbor_eval_common as common  # noqa: E402
import p3_2_offline_verify as p32  # noqa: E402
from eval.harbor import forge_agent  # noqa: E402

DEFAULT_MODEL = "openai/openkodo/deepseek-v4.1-flash-1214"
DEFAULT_TAG = "v1.1.0"
DEFAULT_JOB_NAME = "release-v1.1.0"
EXPECTED_L2_TASKS = 89

MIN_PASS_RATE_PCT = 80.0
ROADMAP_FLOOR_PASSED = 71  # roadmap 写作 "≥ 80%（≥ 71/89）"；71/89 = 79.78%
MAX_RELEASE_COST_USD = 10.0
MIN_COST_REDUCTION_PCT = 50.0
ATIF_REQUIRED_RATIO = 1.0

ELF_MACHINES = {
    3: "x86",
    40: "arm",
    62: "x86_64",
    183: "aarch64",
}
PT_DYNAMIC = 2
PT_INTERP = 3


def inspect_elf(path: Path | str) -> dict[str, Any]:
    """Inspect the ELF header/program headers to confirm a static binary."""
    p = Path(path)
    try:
        with p.open("rb") as f:
            ident = f.read(16)
            if len(ident) < 16 or ident[:4] != b"\x7fELF":
                return {"is_elf": False, "static": False, "error": "not an ELF file"}
            ei_class = ident[4]
            ei_data = ident[5]
            endian = "<" if ei_data == 1 else ">"
            f.seek(16)
            e_type, e_machine = struct.unpack(endian + "HH", f.read(4))
            if ei_class == 2:
                cls = "ELF64"
                f.seek(32)
                phoff = struct.unpack(endian + "Q", f.read(8))[0]
                f.seek(54)
                phentsize, phnum = struct.unpack(endian + "HH", f.read(4))
            elif ei_class == 1:
                cls = "ELF32"
                f.seek(28)
                phoff = struct.unpack(endian + "I", f.read(4))[0]
                f.seek(42)
                phentsize, phnum = struct.unpack(endian + "HH", f.read(4))
            else:
                return {"is_elf": False, "static": False, "error": f"unknown ELF class {ei_class}"}
            types: list[int] = []
            for idx in range(phnum):
                f.seek(phoff + idx * phentsize)
                raw = f.read(4)
                if len(raw) < 4:
                    break
                types.append(struct.unpack(endian + "I", raw)[0])
    except OSError as exc:
        return {"is_elf": False, "static": False, "error": str(exc)}

    has_interp = PT_INTERP in types
    has_dynamic = PT_DYNAMIC in types
    return {
        "is_elf": True,
        "class": cls,
        "endian": "little" if ei_data == 1 else "big",
        "type": e_type,
        "machine_id": e_machine,
        "machine": ELF_MACHINES.get(e_machine, str(e_machine)),
        "has_interp": has_interp,
        "has_dynamic": has_dynamic,
        "static": not has_interp and not has_dynamic,
        "program_header_count": phnum,
    }


def read_go_build_info(
    binary_path: Path | str,
    runner: Callable[[list[str]], tuple[int | None, str, str]] | None = None,
) -> tuple[dict[str, str], str | None]:
    run = runner or p32._default_runner
    rc, out, err = run(["go", "version", "-m", str(binary_path)])
    if rc != 0:
        return {}, f"`go version -m` failed (exit={rc}): {(err or out).strip()[:200]}"
    return forge_agent.parse_go_build_info(out), None


def verify_release_binary(
    binary_path: Path | str | None = None,
    *,
    repo_root: Path | str = REPO_ROOT,
    expected_version: str | None = None,
    expected_commit: str | None = None,
    allow_dirty: bool = False,
    runner: Callable[[list[str]], tuple[int | None, str, str]] | None = None,
    gate: Callable[[Path], dict[str, Any]] | None = None,
) -> dict[str, Any]:
    """Verify the Linux Forge binary static-linking, build info and identity gate."""
    root = Path(repo_root)
    binary = Path(binary_path) if binary_path else common.default_linux_forge_bin(repo_root=root)
    errors: list[str] = []
    warnings: list[str] = []
    result: dict[str, Any] = {
        "ok": False,
        "binary": str(binary),
        "size_bytes": None,
        "elf": None,
        "build_info": {},
        "identity": None,
        "gate_error": None,
        "errors": errors,
        "warnings": warnings,
    }
    if not binary.is_file():
        errors.append(f"Forge Linux 二进制不存在：{binary}")
        return result
    result["size_bytes"] = binary.stat().st_size

    elf = inspect_elf(binary)
    result["elf"] = elf
    if not elf.get("is_elf"):
        errors.append(f"二进制不是有效 ELF：{elf.get('error')}")
    elif not elf.get("static"):
        errors.append(
            f"二进制不是静态链接（PT_INTERP={elf.get('has_interp')} PT_DYNAMIC={elf.get('has_dynamic')}）"
        )

    build_info, info_error = read_go_build_info(binary, runner=runner)
    result["build_info"] = build_info
    if info_error:
        errors.append(info_error)
    else:
        revision = str(build_info.get("vcs.revision") or "").strip().lower()
        if not revision:
            errors.append("构建信息缺少 vcs.revision")
        if build_info.get("GOOS") != "linux":
            errors.append(f"GOOS={build_info.get('GOOS')!r}，期望 'linux'")
        cgo = build_info.get("CGO_ENABLED")
        if cgo is not None and str(cgo) != "0":
            errors.append(f"CGO_ENABLED={cgo!r}，零 CGO 要求为 0")
        modified = str(build_info.get("vcs.modified") or "").strip().lower() in {"1", "true", "yes"}
        if modified and not allow_dirty:
            errors.append("vcs.modified=true（脏工作树构建），默认拒绝")
        trimpath = build_info.get("-trimpath")
        if trimpath is None:
            warnings.append("构建信息未记录 -trimpath=true（build 脚本显式加了 -trimpath）")

    gate_fn = gate
    if gate_fn is None:

        def gate_fn(path: Path) -> dict[str, Any]:
            return common.validate_forge_entry_gate(
                path,
                repo_root=root,
                expected_version=expected_version,
                expected_commit=expected_commit,
                allow_dirty=allow_dirty,
            )

    try:
        identity = gate_fn(binary)
        result["identity"] = identity
        if identity.get("version") is None and identity.get("version_check"):
            warnings.append(f"版本号检查延后：{identity['version_check']}")
    except Exception as exc:
        result["gate_error"] = str(exc)
        errors.append(f"版本/提交门禁未通过：{exc}")
        identity = None

    if identity and build_info:
        rev = str(build_info.get("vcs.revision") or "").strip().lower()
        ident_rev = str(identity.get("revision") or "").strip().lower()
        if rev and ident_rev and rev != ident_rev:
            errors.append(f"门禁 revision {ident_rev[:12]} 与构建信息 {rev[:12]} 不一致")
        head = str(common.git_head_commit(root) or "").strip().lower()
        if head and rev and rev != head and (expected_commit or "").strip().lower() in ("", "head"):
            errors.append(f"二进制 revision {rev[:12]} 与仓库 HEAD {head[:12]} 不一致")
    result["ok"] = not errors
    return result


def _pair_present(cmd: list[str], flag: str, value: str) -> bool:
    for idx in range(len(cmd) - 1):
        if cmd[idx] == flag and cmd[idx + 1] == value:
            return True
    return False


def _ak_present(cmd: list[str], key: str, value: str) -> bool:
    return _pair_present(cmd, "--ak", f"{key}={value}")


def baseline_reference(baseline_path: Path | str | None = None) -> dict[str, Any]:
    path = Path(baseline_path) if baseline_path else common.DEFAULT_BASELINE
    data = p32.load_json(path)
    summary = data.get("summary") or {}
    return {
        "path": str(path),
        "tasks": summary.get("tasks"),
        "passed": summary.get("passed"),
        "overall_pass_rate": summary.get("overall_pass_rate"),
        "cost_usd": summary.get("cost_usd"),
        "cache_tokens": summary.get("cache_tokens"),
        "input_tokens": summary.get("input_tokens"),
        "output_tokens": summary.get("output_tokens"),
    }


def verify_l2_plan(
    *,
    model: str = DEFAULT_MODEL,
    binary_path: Path | str | None = None,
    repo_root: Path | str = REPO_ROOT,
    expected_version: str | None = None,
    expected_commit: str | None = None,
    job_name: str = DEFAULT_JOB_NAME,
) -> dict[str, Any]:
    """Verify the L2 release command policy built by eval_l2_release.py."""
    root = Path(repo_root)
    binary = Path(binary_path) if binary_path else common.default_linux_forge_bin(repo_root=root)
    commit = (expected_commit or common.git_head_commit(root) or "").strip() or None
    cmd = l2.build_l2_command(
        model=model,
        max_turns=128,
        thinking="medium",
        timeout_multiplier=1.0,
        agent_timeout_multiplier=1.0,
        n_concurrent=4,
        n_samples=1,
        jobs_dir="jobs",
        job_name=job_name,
        binary_path=str(binary),
        expected_version=expected_version,
        expected_commit=commit,
        allow_dirty_binary=False,
    )

    checks: list[dict[str, Any]] = []

    def add(name: str, ok: bool, detail: str) -> None:
        checks.append({"name": name, "ok": bool(ok), "detail": detail})

    add("dataset", _pair_present(cmd, "--dataset", common.DEFAULT_DATASET), f"--dataset {common.DEFAULT_DATASET}")
    add("agent", _pair_present(cmd, "--agent", common.FORGE_AGENT), f"--agent {common.FORGE_AGENT}")
    add("max_turns", _ak_present(cmd, "max_turns", "128"), "max_turns=128")
    add("thinking", _ak_present(cmd, "thinking", "medium"), "thinking=medium")
    add(
        "timeout_1.0x",
        _pair_present(cmd, "--timeout-multiplier", "1") and _pair_present(cmd, "--agent-timeout-multiplier", "1"),
        "timeout 1.0x（--timeout-multiplier 1 且 --agent-timeout-multiplier 1）",
    )
    add("job_name", _pair_present(cmd, "--job-name", job_name), f"--job-name {job_name}")
    add("binary_pinned", _ak_present(cmd, "binary_path", str(binary)), f"binary_path={binary}")
    add(
        "commit_pinned",
        bool(commit) and _ak_present(cmd, "expected_commit", str(commit)),
        f"expected_commit={commit}",
    )
    add("sandbox_default", _ak_present(cmd, "sandbox", "false"), "sandbox=false（容器内不启用内层沙箱）")
    if expected_version:
        add(
            "expected_version",
            _ak_present(cmd, "expected_version", expected_version),
            f"expected_version={expected_version}",
        )
    # Plumbing: the release command must be able to carry the v1.1.0 version gate.
    version_cmd = l2.build_l2_command(
        model=model,
        job_name=job_name,
        binary_path=str(binary),
        expected_version=DEFAULT_TAG.lstrip("v"),
        expected_commit=commit,
    )
    add(
        "version_gate_plumbing",
        _ak_present(version_cmd, "expected_version", DEFAULT_TAG.lstrip("v")),
        f"--ak expected_version={DEFAULT_TAG.lstrip('v')} 可注入",
    )

    parser_attrs = vars(l2.build_parser().parse_args(["--dry-run", "--model", model]))
    add(
        "gate_cli_flags",
        all(flag in parser_attrs for flag in ("forge_bin", "expect_version", "expect_commit", "allow_dirty_binary")),
        "eval_l2_release.py 暴露 --forge-bin / --expect-version / --expect-commit / --allow-dirty-binary",
    )

    baseline = baseline_reference()
    expected_tasks = l2.expected_task_count()
    add(
        "task_count",
        expected_tasks == EXPECTED_L2_TASKS and baseline.get("tasks") == EXPECTED_L2_TASKS,
        f"基线 {baseline.get('tasks')} 题（expected_task_count={expected_tasks}）",
    )

    init_params = inspect.signature(forge_agent.ForgeAgent.__init__).parameters
    default_profile = init_params["tool_profile"].default if "tool_profile" in init_params else None
    profile_overrides = [str(part) for part in cmd if str(part).startswith("tool_profile=")]
    add(
        "tool_profile_headless",
        default_profile == "headless"
        and (not profile_overrides or profile_overrides == ["tool_profile=headless"]),
        f"ForgeAgent 默认 tool_profile={default_profile!r}，命令覆盖={profile_overrides or '无（沿用默认）'}",
    )
    atif_version = getattr(forge_agent, "_ATIF_SCHEMA_VERSION", "")
    atif_cap = bool(getattr(forge_agent.ForgeAgent.capabilities, "atif", False))
    add(
        "atif_export",
        atif_cap and hasattr(forge_agent.ForgeAgent, "_export_trajectory") and bool(atif_version),
        f"capabilities.atif={atif_cap}, schema={atif_version}, trajectory.json 导出入口存在",
    )

    errors = [f"{c['name']}: {c['detail']}" for c in checks if not c["ok"]]
    return {
        "ok": not errors,
        "model": model,
        "job_name": job_name,
        "expected_commit": commit,
        "expected_version": expected_version,
        "expected_tasks": expected_tasks,
        "baseline": baseline,
        "command": cmd,
        "checks": checks,
        "errors": errors,
    }


def evaluate_release_acceptance(
    metrics: dict[str, Any],
    baseline: dict[str, Any] | None = None,
) -> dict[str, Any]:
    """Evaluate P3-3 DoD thresholds on real L2 metrics (no fabricated defaults).

    Required metrics keys: ``passed``, ``total``, ``cost_usd``, ``cache_tokens``,
    ``atif_valid_ratio`` (0..1).
    """
    base = baseline or baseline_reference()
    passed = metrics.get("passed")
    total = metrics.get("total")
    cost = metrics.get("cost_usd")
    cache = metrics.get("cache_tokens")
    atif = metrics.get("atif_valid_ratio")

    checks: dict[str, dict[str, Any]] = {}

    def numeric(value: Any) -> bool:
        return isinstance(value, (int, float)) and not isinstance(value, bool)

    valid_counts = isinstance(total, int) and total > 0 and isinstance(passed, int) and 0 <= passed <= total
    pass_rate = (passed / total * 100.0) if valid_counts else None
    checks["pass_rate"] = {
        "ok": bool(valid_counts and pass_rate is not None and pass_rate >= MIN_PASS_RATE_PCT),
        "detail": (
            f"Pass@1={passed}/{total} ({pass_rate:.2f}%)，门槛 ≥ {MIN_PASS_RATE_PCT:g}%"
            if valid_counts
            else f"非法 passed/total={passed!r}/{total!r}"
        ),
    }
    if total == EXPECTED_L2_TASKS:
        roadmap_floor_note = (
            f"roadmap 括号写法 ≥ {ROADMAP_FLOOR_PASSED}/{EXPECTED_L2_TASKS} 实为 "
            f"{ROADMAP_FLOOR_PASSED / EXPECTED_L2_TASKS * 100:.2f}%；严格 80% 需 ≥ 72/89"
        )
        checks["roadmap_floor"] = {
            "ok": isinstance(passed, int) and passed >= ROADMAP_FLOOR_PASSED,
            "detail": roadmap_floor_note,
        }

    base_cost = base.get("cost_usd")
    reduction = None
    if numeric(base_cost) and float(base_cost) > 0 and numeric(cost) and float(cost) >= 0:
        reduction = (float(base_cost) - float(cost)) / float(base_cost) * 100.0
    checks["cost_usd"] = {
        "ok": bool(
            reduction is not None
            and reduction >= MIN_COST_REDUCTION_PCT
            and numeric(cost)
            and float(cost) <= MAX_RELEASE_COST_USD
        ),
        "detail": (
            f"cost=${float(cost):.4f}（≤ ${MAX_RELEASE_COST_USD:.2f}），"
            f"较基线 ${float(base_cost):.2f} 下降 {reduction:.2f}%（要求 ≥ {MIN_COST_REDUCTION_PCT:g}%）"
            if reduction is not None and numeric(cost)
            else f"缺少有效 cost_usd/baseline.cost_usd（{cost!r}/{base_cost!r}）"
        ),
    }
    checks["cache_tokens"] = {
        "ok": isinstance(cache, int) and not isinstance(cache, bool) and cache > 0,
        "detail": f"cache_tokens={cache!r}（要求 > 0）",
    }
    checks["atif"] = {
        "ok": numeric(atif) and abs(float(atif) - ATIF_REQUIRED_RATIO) <= 1e-9,
        "detail": f"atif_valid_ratio={atif!r}（要求 {ATIF_REQUIRED_RATIO:.0%}）",
    }
    checks["total_tasks"] = {
        "ok": isinstance(total, int) and total == base.get("tasks"),
        "detail": f"total={total!r}，基线 tasks={base.get('tasks')!r}",
    }
    accepted = all(entry["ok"] for entry in checks.values())
    return {
        "accepted": accepted,
        "passed": passed,
        "total": total,
        "pass_rate_pct": round(pass_rate, 2) if pass_rate is not None else None,
        "cost_usd": cost,
        "cost_reduction_pct": round(reduction, 2) if reduction is not None else None,
        "baseline": base,
        "checks": checks,
    }


def run_build_script(
    repo_root: Path | str = REPO_ROOT,
    *,
    arch: str = "amd64",
    runner: Callable[..., Any] | None = None,
) -> dict[str, Any]:
    """Rebuild the static Linux binary with eval/harbor/build_linux_binary.sh."""
    root = Path(repo_root)
    bash = shutil.which("bash")
    script = root / "eval" / "harbor" / "build_linux_binary.sh"
    result: dict[str, Any] = {
        "ok": False,
        "command": None,
        "exit_code": None,
        "elapsed_sec": None,
        "output": "",
        "error": None,
    }
    if not script.is_file():
        result["error"] = f"build script missing: {script}"
        return result
    if not bash:
        result["error"] = "bash not found on PATH; run eval/harbor/build_linux_binary.ps1 instead"
        return result
    cmd = [bash, "eval/harbor/build_linux_binary.sh", arch]
    result["command"] = cmd
    started = time.monotonic()
    if runner is not None:
        proc = runner(cmd, cwd=str(root))
        rc = getattr(proc, "returncode", None)
        out = (getattr(proc, "stdout", "") or "") + (getattr(proc, "stderr", "") or "")
        result["exit_code"] = rc
        result["output"] = out
    else:
        try:
            proc = subprocess.run(
                cmd,
                cwd=str(root),
                capture_output=True,
                text=True,
                encoding="utf-8",
                errors="replace",
                timeout=600,
            )
            result["exit_code"] = proc.returncode
            result["output"] = ((proc.stdout or "") + (proc.stderr or "")).strip()
        except (OSError, subprocess.SubprocessError) as exc:
            result["error"] = str(exc)
    result["elapsed_sec"] = round(time.monotonic() - started, 2)
    result["ok"] = result["exit_code"] == 0 and result["error"] is None
    if not result["ok"] and result["error"] is None:
        result["error"] = f"build script exited {result['exit_code']}"
    return result


def _print_binary_report(binary: dict[str, Any]) -> None:
    print("== P3-3 Linux 静态二进制与版本/提交门禁")
    if binary.get("errors") and binary.get("size_bytes") is None:
        for err in binary["errors"]:
            print(f"- [FAIL] {err}")
        return
    size_mb = (binary.get("size_bytes") or 0) / (1024 * 1024)
    elf = binary.get("elf") or {}
    print(
        f"- ELF: {elf.get('class')} {elf.get('machine')} static={elf.get('static')} "
        f"interp={elf.get('has_interp')} dynamic={elf.get('has_dynamic')}"
    )
    info = binary.get("build_info") or {}
    print(
        f"- build: GOOS={info.get('GOOS')} GOARCH={info.get('GOARCH')} CGO_ENABLED={info.get('CGO_ENABLED')} "
        f"-trimpath={info.get('-trimpath')} vcs.revision={str(info.get('vcs.revision') or '')[:12]} "
        f"vcs.modified={info.get('vcs.modified')}"
    )
    print(f"- binary: {binary.get('binary')} ({size_mb:.2f} MiB)")
    identity = binary.get("identity")
    if identity:
        print(
            f"- gate: OK commit={identity.get('revision_short')} modified={identity.get('modified')} "
            f"version={identity.get('version') or 'deferred'}"
        )
    for warning in binary.get("warnings", []):
        print(f"- 提示：{warning}")
    for err in binary.get("errors", []):
        print(f"- [FAIL] {err}")
    print(f"- binary_ok={binary['ok']}")


def _print_plan_report(plan: dict[str, Any]) -> None:
    print("== P3-3 L2 发版命令策略校验")
    for check in plan["checks"]:
        print(f"- [{'OK' if check['ok'] else 'FAIL'}] {check['name']}: {check['detail']}")
    print(f"- 基线：tasks={plan['baseline'].get('tasks')} passed={plan['baseline'].get('passed')} "
          f"cost=${plan['baseline'].get('cost_usd')} cache_tokens={plan['baseline'].get('cache_tokens')}")
    print(f"- 命令：$ {shlex.join(plan['command'])}")
    print(f"- plan_ok={plan['ok']}")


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
    parser = argparse.ArgumentParser(description="P3-3 离线发版校验（Linux 静态二进制 + L2 发版策略门禁）")
    parser.add_argument("--verify", action="store_true", help="运行全部离线校验（默认行为）")
    parser.add_argument("--rebuild", action="store_true", help="校验前先调用 eval/harbor/build_linux_binary.sh 重编")
    parser.add_argument("--model", default=os.environ.get("FORGE_MODEL", "") or DEFAULT_MODEL)
    parser.add_argument("--tag", default=DEFAULT_TAG)
    parser.add_argument("--job-name", default="")
    parser.add_argument("--forge-bin", default="", help="Linux Forge 二进制路径（默认 bin/forge-linux-<arch>）")
    parser.add_argument("--expect-version", default=os.environ.get("FORGE_EXPECTED_VERSION", ""))
    parser.add_argument("--expect-commit", default=os.environ.get("FORGE_EXPECTED_COMMIT", ""))
    parser.add_argument("--allow-dirty-binary", action="store_true")
    parser.add_argument("--require-live", action="store_true", help="live_ready=false 时返回非 0")
    parser.add_argument("--json-out", default="")
    return parser


def main(argv: list[str] | None = None) -> int:
    _configure_stdio()
    args = build_parser().parse_args(argv)
    binary_path = args.forge_bin or None
    expected_version = (args.expect_version or "").strip() or None
    expected_commit = (args.expect_commit or "").strip() or None
    job_name = args.job_name or (f"release-{args.tag}" if args.tag else DEFAULT_JOB_NAME)

    build_result: dict[str, Any] | None = None
    if args.rebuild:
        print("== P3-3 重编 Linux 静态二进制")
        build_result = run_build_script(REPO_ROOT)
        print(f"$ {shlex.join(build_result['command'] or ['(unavailable)'])}")
        if build_result.get("output"):
            print(build_result["output"])
        print(f"- exit={build_result['exit_code']} elapsed={build_result['elapsed_sec']}s ok={build_result['ok']}")
        if not build_result["ok"]:
            print(f"- [FAIL] {build_result.get('error')}")
            if args.json_out:
                out = Path(args.json_out)
                out.parent.mkdir(parents=True, exist_ok=True)
                out.write_text(
                    json.dumps({"tier": "P3-3", "build": build_result}, ensure_ascii=False, indent=2) + "\n",
                    encoding="utf-8",
                )
            return 1

    binary = verify_release_binary(
        binary_path,
        expected_version=expected_version,
        expected_commit=expected_commit,
        allow_dirty=args.allow_dirty_binary,
    )
    _print_binary_report(binary)

    plan = verify_l2_plan(
        model=args.model,
        binary_path=binary_path,
        expected_version=expected_version,
        expected_commit=expected_commit,
        job_name=job_name,
    )
    _print_plan_report(plan)

    probe = p32.probe_environment(binary_path=binary_path)
    print("== P3-3 真实 L2 89 题运行前置条件")
    print(f"- live_ready={probe['live_ready']}")
    if probe["blockers"]:
        print("- 精确阻塞项：")
        for blocker in probe["blockers"]:
            print(f"    - {blocker}")
    for warning in probe["warnings"]:
        print(f"- 提示：{warning}")
    print("- L2 真实指标（Pass@1/cache_tokens/费用/ATIF 校验率）：未采集（live_ready=False 或未运行）")

    payload = {
        "tier": "P3-3",
        "build": build_result,
        "binary": binary,
        "plan": plan,
        "probe": probe,
        "live_metrics": None,
    }
    if args.json_out:
        out = Path(args.json_out)
        out.parent.mkdir(parents=True, exist_ok=True)
        out.write_text(json.dumps(payload, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")

    if not binary["ok"] or not plan["ok"]:
        return 1
    if args.require_live and not probe["live_ready"]:
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
