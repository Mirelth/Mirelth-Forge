#!/usr/bin/env python3
"""静态二进制体积测量脚本（M5-5，目标 ≤ 28 MB）。

测量 Linux 静态 Forge 二进制体积（十进制 MB = 1,000,000 bytes），校验 ELF
是否静态链接（无 ``PT_INTERP`` / ``PT_DYNAMIC``），并可与
``CGO_ENABLED=0 GOOS=linux GOARCH=<arch> go build -trimpath -ldflags "-s -w"``
构建命令配合使用。无 Go 工具链/无二进制时可 ``--dry-run`` 仅打印构建与目标。

示例::

    python scripts/measure_binary_size.py --dry-run --build --arch amd64
    python scripts/measure_binary_size.py --binary bin/forge-linux-amd64 --enforce
    python scripts/measure_binary_size.py --build --arch amd64 --require-static \\
        --json-out eval-reports/binary-size.json --md-out eval-reports/binary-size.md
"""

from __future__ import annotations

import argparse
import json
import os
import struct
import subprocess
import sys
from pathlib import Path
from typing import Any

SCRIPTS_DIR = Path(__file__).resolve().parent
if str(SCRIPTS_DIR) not in sys.path:
    sys.path.insert(0, str(SCRIPTS_DIR))

import harbor_eval_common as common  # noqa: E402

TARGET_MAX_MB = 28.0
BYTES_PER_MB = 1_000_000
PT_LOAD = 1
PT_DYNAMIC = 2
PT_INTERP = 3
ELF_MACHINES = {
    3: "x86",
    40: "arm",
    62: "amd64",
    183: "arm64",
    243: "riscv64",
}


def build_command(
    *,
    arch: str = "amd64",
    out_path: Path | str | None = None,
    repo_root: Path | str | None = None,
    trimpath: bool = True,
    ldflags: str = "-s -w -funcalign=1",
) -> list[str]:
    root = Path(repo_root) if repo_root is not None else common.REPO_ROOT
    # Preserve an explicit out_path string verbatim so POSIX-style paths such
    # as /tmp/forge-arm64 are not rewritten to backslashes on Windows.
    out = str(out_path) if out_path is not None else str(root / "bin" / f"forge-linux-{arch}")
    cmd = ["go", "build"]
    if trimpath:
        cmd.append("-trimpath")
    if ldflags:
        cmd.extend(["-ldflags", ldflags])
    # Disabling inlining across the build trims code size (~3 MB) while
    # keeping every feature; -funcalign=1 removes linker function padding.
    cmd.extend(["-gcflags", "all=-l", "-o", out, "./cmd/forge"])
    return cmd


def build_env(arch: str = "amd64") -> dict[str, str]:
    env = dict(os.environ)
    env.update({"CGO_ENABLED": "0", "GOOS": "linux", "GOARCH": arch})
    return env


def inspect_elf(path: Path | str) -> dict[str, Any]:
    """Parse ELF program headers to report arch and whether the binary is static."""
    file_path = Path(path)
    info: dict[str, Any] = {
        "elf": False,
        "static": None,
        "arch": "",
        "has_interp": False,
        "has_dynamic": False,
        "error": "",
    }
    try:
        with file_path.open("rb") as fh:
            header = fh.read(64)
            if len(header) < 52 or header[:4] != b"\x7fELF":
                return info
            elf_class = header[4]
            data_encoding = header[5]
            endian = "<" if data_encoding == 1 else ">"
            if elf_class not in (1, 2):
                info["error"] = f"unsupported ELF class {elf_class}"
                return info
            if elf_class == 2:
                if len(header) < 64:
                    return info
                (e_type, e_machine) = struct.unpack(endian + "HH", header[16:20])
                (e_phoff,) = struct.unpack(endian + "Q", header[32:40])
                (e_phentsize, e_phnum) = struct.unpack(endian + "HH", header[54:58])
            else:
                (e_type, e_machine) = struct.unpack(endian + "HH", header[16:20])
                (e_phoff,) = struct.unpack(endian + "I", header[28:32])
                (e_phentsize, e_phnum) = struct.unpack(endian + "HH", header[42:46])
            info["elf"] = True
            info["arch"] = ELF_MACHINES.get(e_machine, f"machine-{e_machine}")
            if e_phnum == 0 or e_phentsize < 32:
                info["static"] = None
                info["error"] = "ELF has no usable program headers"
                return info
            fh.seek(e_phoff)
            for _ in range(e_phnum):
                ph = fh.read(e_phentsize)
                if len(ph) < 32:
                    break
                (p_type,) = struct.unpack(endian + "I", ph[:4])
                if p_type == PT_INTERP:
                    info["has_interp"] = True
                elif p_type == PT_DYNAMIC:
                    info["has_dynamic"] = True
            info["static"] = not info["has_interp"] and not info["has_dynamic"]
    except OSError as exc:
        info["error"] = str(exc)
    return info


def measure_binary(
    path: Path | str,
    *,
    target_mb: float = TARGET_MAX_MB,
    require_static: bool = False,
) -> dict[str, Any]:
    binary = Path(path)
    target_bytes = int(target_mb * BYTES_PER_MB)
    report: dict[str, Any] = {
        "schema_version": 1,
        "path": str(binary),
        "exists": binary.is_file(),
        "size_bytes": 0,
        "size_mb": 0.0,
        "target_max_mb": target_mb,
        "target_max_bytes": target_bytes,
        "size_ok": False,
        "elf": {"elf": False, "static": None, "arch": ""},
        "static": None,
        "arch": "",
        "static_ok": True,
        "require_static": require_static,
        "compliant": False,
        "error": "",
    }
    if not binary.is_file():
        report["error"] = f"binary not found: {binary}"
        return report
    size = binary.stat().st_size
    report["size_bytes"] = size
    report["size_mb"] = round(size / BYTES_PER_MB, 2)
    report["size_ok"] = size <= target_bytes
    elf = inspect_elf(binary)
    report["elf"] = {
        "elf": elf["elf"],
        "static": elf["static"],
        "arch": elf["arch"],
        "has_interp": elf.get("has_interp", False),
        "has_dynamic": elf.get("has_dynamic", False),
    }
    report["static"] = elf["static"]
    report["arch"] = elf["arch"]
    if require_static:
        report["static_ok"] = bool(elf["elf"] and elf["static"] is True)
    else:
        report["static_ok"] = elf["static"] is not False
    report["compliant"] = bool(report["size_ok"] and report["static_ok"])
    return report


def render_markdown(report: dict[str, Any]) -> str:
    lines = [
        "# Forge 静态二进制体积测量（M5-5）",
        "",
        f"- 目标：≤ **{report.get('target_max_mb', TARGET_MAX_MB):g} MB**（十进制 MB = 1,000,000 bytes）",
        f"- 二进制：`{report.get('path')}`",
        f"- 实测体积：**{report.get('size_mb', 0.0):.2f} MB**（{report.get('size_bytes', 0):,} bytes）",
        f"- 体积达标：{'✓ PASS' if report.get('size_ok') else '✗ FAIL'}",
        f"- ELF 静态链接：{report.get('static')}（arch={report.get('arch') or '-'}，"
        f"interp={report['elf'].get('has_interp') if isinstance(report.get('elf'), dict) else '-'}，"
        f"dynamic={report['elf'].get('has_dynamic') if isinstance(report.get('elf'), dict) else '-'}）",
        f"- 静态链接要求：{'✓ PASS' if report.get('static_ok') else '✗ FAIL'}",
        f"- 合规结论：{'**PASS**' if report.get('compliant') else '**FAIL**'}",
    ]
    if report.get("error"):
        lines.append(f"- 错误：{report['error']}")
    lines.append("")
    lines.append("复测命令：")
    lines.append("")
    lines.append("```bash")
    lines.append("python scripts/measure_binary_size.py --build --arch amd64 --require-static --enforce")
    lines.append("```")
    lines.append("")
    return "\n".join(lines)


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description="静态二进制体积测量（M5-5，≤28 MB）")
    parser.add_argument("--binary", default="", help="待测二进制（默认 bin/forge-linux-<arch>）")
    parser.add_argument("--arch", default="amd64")
    parser.add_argument("--target-mb", type=float, default=TARGET_MAX_MB)
    parser.add_argument("--build", action="store_true", help="先执行静态 go build")
    parser.add_argument("--dry-run", action="store_true", help="仅打印构建/测量计划，不执行")
    parser.add_argument(
        "--require-static",
        action="store_true",
        help="要求 ELF 为静态链接（无 PT_INTERP/PT_DYNAMIC）",
    )
    parser.add_argument(
        "--enforce",
        action="store_true",
        help="不达标（超体积或未通过静态要求）时返回 1",
    )
    parser.add_argument("--json-out", default="")
    parser.add_argument("--md-out", default="")
    return parser


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    default_bin = common.REPO_ROOT / "bin" / f"forge-linux-{args.arch}"
    target = Path(args.binary) if args.binary else default_bin
    out_arg = args.binary if args.binary else str(target)
    cmd = build_command(arch=args.arch, out_path=out_arg, repo_root=common.REPO_ROOT)

    if args.dry_run:
        print(
            f"Target: {out_arg} | max {args.target_mb:g} MB | "
            f"static={'required' if args.require_static else 'reported'}"
        )
        if args.build:
            print("Build env: CGO_ENABLED=0 GOOS=linux GOARCH=" + args.arch)
            print("$ " + common.format_command(cmd))
        else:
            print("(no --build; measuring existing binary)")
        return 0

    if args.build:
        print("Build env: CGO_ENABLED=0 GOOS=linux GOARCH=" + args.arch)
        print("$ " + common.format_command(cmd))
        proc = subprocess.run(
            cmd, cwd=str(common.REPO_ROOT), env=build_env(args.arch)
        )
        if proc.returncode != 0:
            print(f"error: static build failed with exit code {proc.returncode}", file=sys.stderr)
            return 2

    report = measure_binary(target, target_mb=args.target_mb, require_static=args.require_static)
    md = render_markdown(report)
    if args.json_out:
        out = Path(args.json_out)
        out.parent.mkdir(parents=True, exist_ok=True)
        out.write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    if args.md_out:
        out = Path(args.md_out)
        out.parent.mkdir(parents=True, exist_ok=True)
        out.write_text(md + "\n", encoding="utf-8")
    if not args.json_out and not args.md_out:
        print(md)
    else:
        print(
            f"measured {report['path']}: {report['size_mb']:.2f} MB "
            f"(target ≤ {report['target_max_mb']:g} MB, compliant={report['compliant']})"
        )
    if not report["exists"]:
        return 2
    if args.enforce and not report["compliant"]:
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
