#!/usr/bin/env python3
"""L0 门禁：离线快速回归（PR 默认 < 1 分钟，零 API 成本）。

默认（fast 模式）：
1. Harbor 适配器 + 失败聚类/分层脚本的离线单元测试；
2. S+ 守卫接入校验（3 项 S+ 守卫须同时存在于 `internal/eval` 测试与
   ``docs/eval.md`` 守卫列表）；
3. ``forge --eval --eval-suite realworld --eval-scripted`` 管线自检
   （脚本化 provider 固定 11/21 通过，零工具错误、零截断）；
4. ``go test ./internal/eval -count=1 -run 'TestRealworldRegressionSuite|TestRealworldSuiteScriptedBaseline'``
   （离线守卫回归 + P2-5/S+ 守卫组 + 脚本化 realworld 基线）。

加 ``--full`` 时第 4 步改为完整 ``go test ./internal/eval -count=1``（完整套件约 80s，
含全部 realworld 种子结构与验证测试），用于发版前全量门禁。``--fast`` 保留为
兼容别名（与默认等价）。

示例::

    python scripts/eval_l0_gate.py                 # PR 默认门禁（fast，< 1 分钟）
    python scripts/eval_l0_gate.py --full          # 完整 internal/eval 测试（约 70s）
    python scripts/eval_l0_gate.py --skip-go-test
"""

from __future__ import annotations

import argparse
import json
import os
import shutil
import subprocess
import sys
import tempfile
import time
from pathlib import Path
from typing import Any

SCRIPTS_DIR = Path(__file__).resolve().parent
REPO_ROOT = SCRIPTS_DIR.parent
if str(SCRIPTS_DIR) not in sys.path:
    sys.path.insert(0, str(SCRIPTS_DIR))

EXPECTED_TOTAL = 21
EXPECTED_PASSED = 11
TARGET_SECONDS = 60.0
GO_EVAL_TEST_PATTERN = "TestRealworldRegressionSuite|TestRealworldSuiteScriptedBaseline"
SPLUS_GUARD_TEST = "TestRealworldRegressionSuiteSPlusGuards"
SPLUS_GUARD_IDS = (
    "regression-progress-ledger-multi-session",
    "regression-memory-fts-cjk-hybrid",
    "regression-native-loop-steer-and-time-budget",
)


def default_forge_bin() -> Path | None:
    env = os.environ.get("FORGE_BIN")
    if env:
        return Path(env)
    for name in ("forge.exe", "forge"):
        cand = REPO_ROOT / "bin" / name
        if cand.is_file():
            return cand
    return None


def ensure_forge_bin(explicit: str | None, build_if_missing: bool = True) -> tuple[Path | None, Path | None]:
    """Return (forge_binary, temp_build_dir_to_cleanup)."""
    if explicit:
        path = Path(explicit)
        if not path.is_file():
            raise FileNotFoundError(f"forge binary not found: {path}")
        return path, None
    existing = default_forge_bin()
    if existing is not None and existing.is_file():
        return existing, None
    if not build_if_missing:
        return None, None
    tmp_dir = Path(tempfile.mkdtemp(prefix="forge-l0-build-"))
    exe = "forge.exe" if os.name == "nt" else "forge"
    target = tmp_dir / exe
    cmd = ["go", "build", "-o", str(target), "./cmd/forge"]
    proc = subprocess.run(cmd, cwd=str(REPO_ROOT))
    if proc.returncode != 0 or not target.is_file():
        shutil.rmtree(tmp_dir, ignore_errors=True)
        raise RuntimeError("go build ./cmd/forge failed")
    return target, tmp_dir


def verify_scripted_report(report_path: Path) -> list[str]:
    """Validate the scripted realworld report; return list of failure messages."""
    errors: list[str] = []
    if not report_path.is_file():
        return [f"scripted eval report missing: {report_path}"]
    try:
        report = json.loads(report_path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        return [f"scripted eval report unreadable: {exc}"]
    total = report.get("total")
    passed = report.get("passed")
    if total != EXPECTED_TOTAL:
        errors.append(f"total={total}, expected {EXPECTED_TOTAL}")
    if passed != EXPECTED_PASSED:
        errors.append(f"passed={passed}, expected {EXPECTED_PASSED}")
    if report.get("truncationRate") not in (0, 0.0, None):
        errors.append(f"truncationRate={report.get('truncationRate')}, expected 0")
    if report.get("toolErrorRate") not in (0, 0.0, None):
        errors.append(f"toolErrorRate={report.get('toolErrorRate')}, expected 0")
    results = report.get("results")
    if not isinstance(results, list) or len(results) != EXPECTED_TOTAL:
        errors.append("results list missing or wrong length")
    else:
        passed_ids = sorted(r.get("id") for r in results if r.get("passed"))
        if len(passed_ids) != EXPECTED_PASSED:
            errors.append(f"result passed count={len(passed_ids)}, expected {EXPECTED_PASSED}")
    return errors


def verify_splus_guards_wiring() -> list[str]:
    """Keep the 3 S+ L0 guards wired into the Go suite and docs/eval.md."""
    errors: list[str] = []
    test_file = REPO_ROOT / "internal" / "eval" / "realworld_regression_test.go"
    docs_file = REPO_ROOT / "docs" / "eval.md"
    try:
        test_src = test_file.read_text(encoding="utf-8")
    except OSError as exc:
        return [f"cannot read {test_file.relative_to(REPO_ROOT)}: {exc}"]
    try:
        docs_src = docs_file.read_text(encoding="utf-8")
    except OSError as exc:
        errors.append(f"cannot read {docs_file.relative_to(REPO_ROOT)}: {exc}")
        docs_src = ""
    if SPLUS_GUARD_TEST not in test_src:
        errors.append(f"missing {SPLUS_GUARD_TEST} in {test_file.relative_to(REPO_ROOT)}")
    if "TestRealworldRegressionSuite" not in GO_EVAL_TEST_PATTERN:
        errors.append("go eval -run pattern no longer selects the S+ guard suite")
    for guard_id in SPLUS_GUARD_IDS:
        if guard_id not in test_src:
            errors.append(f"guard {guard_id} missing from {test_file.relative_to(REPO_ROOT)}")
        if guard_id not in docs_src:
            errors.append(f"guard {guard_id} missing from {docs_file.relative_to(REPO_ROOT)}")
    return errors


def build_steps(args: argparse.Namespace) -> list[dict[str, Any]]:
    steps: list[dict[str, Any]] = []
    env = dict(os.environ)
    root = str(REPO_ROOT)
    existing = [p for p in env.get("PYTHONPATH", "").split(os.pathsep) if p]
    if root not in existing:
        existing.insert(0, root)
    env["PYTHONPATH"] = os.pathsep.join(existing)

    def add(name: str, cmd: list[str], *, kind: str = "command", timeout: float = 180.0) -> None:
        steps.append(
            {
                "name": name,
                "cmd": cmd,
                "kind": kind,
                "timeout": timeout,
                "env": env,
            }
        )

    add(
        "python: harbor adapter tests",
        [sys.executable, "-m", "unittest", "eval.harbor.test_forge_agent"],
        timeout=60.0,
    )
    if (SCRIPTS_DIR / "test_classify_harbor_failures.py").is_file():
        add(
            "python: failure classifier tests",
            [sys.executable, str(SCRIPTS_DIR / "test_classify_harbor_failures.py")],
            timeout=60.0,
        )
    if (SCRIPTS_DIR / "test_eval_tiers.py").is_file():
        add(
            "python: tier scripts tests",
            [sys.executable, str(SCRIPTS_DIR / "test_eval_tiers.py")],
            timeout=60.0,
        )
    for label, filename in (
        ("python: harness comparison tests", "test_compare_harbor_harnesses.py"),
        ("python: M1-2 multi-swe/toolcall tests", "test_m1_2_eval_scripts.py"),
        ("python: M1-4/M5-5 eval scripts tests", "test_m1_eval_scripts.py"),
        ("python: osworld lite tests", "test_p3_5_osworld_lite.py"),
        ("python: p3.2 offline verify tests", "p3_2_offline_verify_test.py"),
        ("python: p3.3 offline verify tests", "p3_3_offline_verify_test.py"),
    ):
        if (SCRIPTS_DIR / filename).is_file():
            add(
                label,
                [sys.executable, str(SCRIPTS_DIR / filename)],
                timeout=60.0,
            )
    add(
        "python: S+ guard wiring check",
        ["<SPLUS_GUARD_CHECK>"],
        kind="splus_wiring",
        timeout=10.0,
    )
    if not args.skip_forge:
        add(
            "forge: scripted realworld eval",
            [
                "<FORGE_BIN>",
                "--eval",
                "--eval-suite",
                "realworld",
                "--eval-scripted",
                "--eval-runs",
                "1",
                "--eval-workers",
                str(args.eval_workers),
                "--eval-json",
                "<TMP_REPORT>",
            ],
            kind="forge_scripted",
            timeout=args.forge_timeout,
        )
    if not args.skip_go_test:
        go_cmd = ["go", "test", "./internal/eval", "-count=1"]
        if not getattr(args, "full", False):
            go_cmd.extend(["-run", GO_EVAL_TEST_PATTERN])
        add("go: internal/eval tests", go_cmd, timeout=args.go_test_timeout)
    return steps


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description="L0 离线快速门禁（默认 fast < 1 分钟）")
    parser.add_argument("--forge-bin", default=None, help="forge 可执行文件路径（默认 bin/forge[.exe] 或临时 go build）")
    parser.add_argument("--eval-workers", type=int, default=4)
    parser.add_argument("--skip-forge", action="store_true")
    parser.add_argument("--skip-go-test", action="store_true")
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument(
        "--full",
        action="store_true",
        help="跑完整 go test ./internal/eval（约 80s；不适用于 1 分钟 PR 门禁目标）",
    )
    mode.add_argument(
        "--fast",
        action="store_true",
        help="兼容别名：PR 默认 already fast",
    )
    parser.add_argument("--forge-timeout", type=float, default=90.0)
    parser.add_argument("--go-test-timeout", type=float, default=240.0)
    parser.add_argument("--json-out", default="", help="写入 L0 运行摘要 JSON")
    return parser


def main(argv: list[str] | None = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    mode_name = "full" if args.full else "fast"

    cleaned_dirs: list[Path] = []
    forge_bin: Path | None = None
    if not args.skip_forge:
        try:
            forge_bin, tmp_dir = ensure_forge_bin(args.forge_bin)
            if tmp_dir is not None:
                cleaned_dirs.append(tmp_dir)
        except (OSError, RuntimeError) as exc:
            print(f"error: {exc}", file=sys.stderr)
            return 1

    results: list[dict[str, Any]] = []
    failed = False
    started_all = time.monotonic()
    with tempfile.TemporaryDirectory(prefix="forge-l0-") as tmp_dir:
        report_path = Path(tmp_dir) / "scripted.json"
        steps = build_steps(args)
        for step in steps:
            print(f"\n== {step['name']}")
            sys.stdout.flush()
            t0 = time.monotonic()
            if step["kind"] == "splus_wiring":
                step_errors = verify_splus_guards_wiring()
                elapsed = time.monotonic() - t0
                code = 0 if not step_errors else 1
                ok = code == 0
                results.append(
                    {
                        "name": step["name"],
                        "command": ["<builtin:verify_splus_guards_wiring>"],
                        "exit_code": code,
                        "elapsed_sec": round(elapsed, 2),
                        "ok": ok,
                        "errors": step_errors,
                        "note": "",
                    }
                )
                print(f"-- {'OK' if ok else 'FAIL'} ({elapsed:.1f}s)")
                for err in step_errors:
                    print(f"   error: {err}")
                if not ok:
                    failed = True
                continue
            cmd = [
                str(forge_bin) if c == "<FORGE_BIN>" and forge_bin is not None else
                str(report_path) if c == "<TMP_REPORT>" else c
                for c in step["cmd"]
            ]
            print("$ " + " ".join(cmd))
            sys.stdout.flush()
            try:
                proc = subprocess.run(
                    cmd,
                    cwd=str(REPO_ROOT),
                    env=step["env"],
                    timeout=step["timeout"],
                )
                code = proc.returncode
                note = ""
            except subprocess.TimeoutExpired:
                code = 124
                note = f"timeout after {step['timeout']:.0f}s"
            except FileNotFoundError as exc:
                code = 127
                note = str(exc)
            elapsed = time.monotonic() - t0

            ok = code == 0
            step_errors: list[str] = []
            if step["kind"] == "forge_scripted":
                # CLI exits 1 when unscripted cases fail; validate the report instead.
                if code not in (0, 1):
                    ok = False
                    step_errors.append(f"forge exited {code}")
                else:
                    step_errors.extend(verify_scripted_report(report_path))
                    ok = not step_errors
            else:
                if not ok:
                    step_errors.append(f"exit code {code}")
            results.append(
                {
                    "name": step["name"],
                    "command": cmd,
                    "exit_code": code,
                    "elapsed_sec": round(elapsed, 2),
                    "ok": ok,
                    "errors": step_errors,
                    "note": note,
                }
            )
            status = "OK" if ok else "FAIL"
            print(f"-- {status} ({elapsed:.1f}s)")
            if note:
                print(f"   {note}")
            for err in step_errors:
                print(f"   error: {err}")
            if not ok:
                failed = True

    for d in cleaned_dirs:
        shutil.rmtree(d, ignore_errors=True)

    total_elapsed = time.monotonic() - started_all
    summary = {
        "tier": "L0",
        "mode": mode_name,
        "ok": not failed,
        "elapsed_sec": round(total_elapsed, 2),
        "target_sec": TARGET_SECONDS if mode_name == "fast" else None,
        "within_target": total_elapsed <= TARGET_SECONDS if mode_name == "fast" else None,
        "steps": results,
    }
    print("\n== L0 summary")
    for row in results:
        print(f"- [{'OK' if row['ok'] else 'FAIL'}] {row['name']}: {row['elapsed_sec']:.1f}s")
    if mode_name == "fast":
        print(f"Total: {total_elapsed:.1f}s (fast mode, target < {TARGET_SECONDS:.0f}s)")
        if total_elapsed > TARGET_SECONDS:
            print("warning: L0 fast mode exceeded the 60s target; check slow steps or run on warm Go build cache")
    else:
        print(
            f"Total: {total_elapsed:.1f}s (full mode; PR gate target < {TARGET_SECONDS:.0f}s "
            "applies to default fast mode)"
        )
    if args.json_out:
        out = Path(args.json_out)
        out.parent.mkdir(parents=True, exist_ok=True)
        out.write_text(json.dumps(summary, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    return 1 if failed else 0


if __name__ == "__main__":
    raise SystemExit(main())
