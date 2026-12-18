#!/usr/bin/env python3
"""Stage a Harbor upstream PR bundle for the Forge agent adapter.

The bundle is written outside git tracking (default: dist-release/harbor-pr/)
and contains:
  - files/<destination>: forge_agent.py, its offline unit tests, and docs with
    Forge-repo paths/imports rewritten for the upstream Harbor layout;
  - manifest.json / MANIFEST.txt: per-file source, destination, size, SHA-256
    and the transformations applied;
  - PATCH_INSTRUCTIONS.md: copy/test/commit steps for a Harbor fork;
  - PR_BODY.md: PR description template (live scores remain explicit pending).

This helper only stages files locally. It never contacts GitHub, never creates
a commit, and never fabricates benchmark results.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import re
import subprocess
import sys
from pathlib import Path, PurePosixPath, PureWindowsPath
from typing import Any

DEFAULT_AGENT_DEST = "harbor/agents/installed/forge.py"
DEFAULT_TEST_DEST = "tests/agents/installed/test_forge.py"
DEFAULT_DOCS_DEST = "docs/agents/forge.md"

SOURCES = {
    "agent": "eval/harbor/forge_agent.py",
    "test": "eval/harbor/test_forge_agent.py",
    "docs": "eval/harbor/README.md",
}


class BundleError(RuntimeError):
    pass


def repo_root_default() -> Path:
    return Path(__file__).resolve().parents[2]


def _sha256(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def _validate_dest(dest: str, label: str) -> str:
    normalized = dest.replace("\\", "/")
    if normalized.startswith("/"):
        raise BundleError(f"invalid {label} destination (absolute or UNC): {dest}")
    if PureWindowsPath(dest).drive or PureWindowsPath(dest).root:
        raise BundleError(f"invalid {label} destination (drive-qualified): {dest}")
    if ":" in normalized:
        raise BundleError(f"invalid {label} destination (colon in path): {dest}")
    pure = PurePosixPath(normalized)
    if pure.is_absolute() or ".." in pure.parts or not pure.parts or not pure.name:
        raise BundleError(f"invalid {label} destination: {dest}")
    if pure.suffix == "":
        raise BundleError(f"{label} destination must include a file name: {dest}")
    return pure.as_posix()


def _module_from_dest(dest: str) -> str:
    pure = PurePosixPath(dest)
    if pure.name == "__init__.py":
        parts = pure.parts[:-1]
    else:
        parts = pure.with_suffix("").parts
    if not parts:
        raise BundleError(f"cannot derive module name from destination: {dest}")
    return ".".join(parts)


def _parents_index_for_dest(dest: str) -> int:
    # For dest "harbor/agents/installed/forge.py" the repo root is parents[3];
    # for the in-repo source "eval/harbor/forge_agent.py" it is parents[2].
    return len(PurePosixPath(dest).parts) - 1


def transform_agent(text: str, agent_dest: str) -> tuple[str, list[str]]:
    target_index = _parents_index_for_dest(agent_dest)
    pattern = re.compile(r"_REPO_ROOT = Path\(__file__\)\.resolve\(\)\.parents\[(\d+)\]")
    matches = pattern.findall(text)
    if len(matches) != 1:
        raise BundleError(
            "expected exactly one `_REPO_ROOT = Path(__file__).resolve().parents[N]` "
            f"line in forge_agent.py, found {len(matches)}"
        )
    current = matches[0]
    if int(current) == target_index:
        return text, []
    updated = pattern.sub(
        f"_REPO_ROOT = Path(__file__).resolve().parents[{target_index}]", text, count=1
    )
    note = (
        f"_REPO_ROOT: Path(__file__).resolve().parents[{current}] -> "
        f"parents[{target_index}] for '{agent_dest}'"
    )
    return updated, [note]


def transform_test(text: str, agent_dest: str) -> tuple[str, list[str]]:
    module = _module_from_dest(agent_dest)
    notes: list[str] = []
    updated, n_import = re.subn(
        r"from\s+eval\.harbor\.forge_agent\s+import\b",
        f"from {module} import",
        text,
        count=1,
    )
    if n_import != 1:
        raise BundleError(
            f"expected one `from eval.harbor.forge_agent import ...` in test_forge_agent.py, found {n_import}"
        )
    notes.append(f"test import: eval.harbor.forge_agent -> {module}")
    updated, n_mock = re.subn(
        r"\"eval\.harbor\.forge_agent\.",
        f"\"{module}.",
        updated,
    )
    if n_mock == 0:
        raise BundleError(
            "expected at least one '\"eval.harbor.forge_agent.' patch target in test_forge_agent.py"
        )
    notes.append(f"test mock target: eval.harbor.forge_agent.* -> {module}.* ({n_mock} replacement(s))")
    if "eval.harbor" in updated:
        raise BundleError(
            "staged test file still mentions eval.harbor; extend transform_test() for the new reference"
        )
    return updated, notes


DOCS_BUILD_SECTION_OLD = """## 第一步：交叉编译 Linux 二进制

在仓库根目录执行：

```powershell
.\\eval\\harbor\\build_linux_binary.ps1
```

Linux / macOS 可使用：

```bash
./eval/harbor/build_linux_binary.sh
```

默认生成 `bin/forge-linux-amd64`（若容器为 ARM64 可传 `-Arch arm64`）。
"""

DOCS_BUILD_SECTION_NEW = """## 第一步：准备 Linux 二进制

请从 [Forge releases](https://github.com/Mirelth/Mirelth-Forge/releases) 获取 Linux 二进制，或按 Forge 仓库的交叉编译脚本自行构建，并通过 `--ak binary_path=<path>` 或 `FORGE_LINUX_BIN` 指向该文件（默认 `bin/forge-linux-amd64`；ARM64 容器使用 `arm64`）。
"""


def transform_docs(
    text: str, agent_dest: str, test_dest: str = DEFAULT_TEST_DEST
) -> tuple[str, list[str]]:
    module = _module_from_dest(agent_dest)
    notes: list[str] = []

    updated, n = re.subn(r"eval\.harbor\.forge_agent", module, text)
    if n == 0:
        raise BundleError(
            "expected at least one `eval.harbor.forge_agent` reference in eval/harbor/README.md"
        )
    notes.append(f"README agent module: eval.harbor.forge_agent -> {module} ({n} replacement(s))")

    if DOCS_BUILD_SECTION_OLD not in updated:
        raise BundleError(
            "eval/harbor/README.md binary build section changed; update DOCS_BUILD_SECTION_OLD/NEW in stage_bundle.py"
        )
    updated = updated.replace(DOCS_BUILD_SECTION_OLD, DOCS_BUILD_SECTION_NEW, 1)
    notes.append("README binary build section: Forge repo build scripts -> releases/binary_path guidance")

    pythonpath_heading = "在仓库根目录执行（需设置 `PYTHONPATH` 使 `harbor` 能导入 `eval.harbor`）："
    if pythonpath_heading not in updated:
        raise BundleError(
            "eval/harbor/README.md PYTHONPATH heading changed; update transform_docs() in stage_bundle.py"
        )
    updated = updated.replace(pythonpath_heading, "在 Harbor 仓库根目录执行：", 1)
    notes.append("README smoke-test heading: removed Forge-repo PYTHONPATH instruction")

    updated, n_env = re.subn(
        r"^\$env:PYTHONPATH = \(Get-Location\)\.Path\n(?:\n)?", "", updated, flags=re.M
    )
    if n_env != 2:
        raise BundleError(
            f"expected 2 `$env:PYTHONPATH = (Get-Location).Path` lines in eval/harbor/README.md, found {n_env}"
        )
    notes.append(f"README PowerShell command blocks: removed {n_env} PYTHONPATH lines")

    unittest_cmd = "PYTHONPATH=. python -m unittest eval.harbor.test_forge_agent"
    if unittest_cmd not in updated:
        raise BundleError(
            "eval/harbor/README.md offline unit-test command changed; update transform_docs() in stage_bundle.py"
        )
    updated = updated.replace(
        unittest_cmd, f"python -m pytest {test_dest} -q", 1
    )
    notes.append(f"README unit-test command: {unittest_cmd} -> python -m pytest {test_dest} -q")

    harness_config = "配置见 `eval/harbor/harness_comparison.json`"
    if harness_config not in updated:
        raise BundleError(
            "eval/harbor/README.md harness-comparison config reference changed; update transform_docs() in stage_bundle.py"
        )
    updated = updated.replace(harness_config, "配置见 Forge 仓库的 `harness_comparison.json`", 1)
    notes.append("README harness-comparison config: eval/harbor path -> Forge repository reference")

    link_prefix = "../../docs/eval-baselines/"
    n_links = updated.count(link_prefix)
    if n_links:
        updated = updated.replace(
            link_prefix,
            "https://github.com/Mirelth/Mirelth-Forge/blob/main/docs/eval-baselines/",
        )
        notes.append(f"README Forge-baseline doc links: relative -> GitHub URLs ({n_links} link(s))")

    for leftover in ("eval.harbor", "eval/harbor", "PYTHONPATH"):
        if leftover in updated:
            raise BundleError(
                f"staged docs still mention {leftover!r}; extend transform_docs() for the new reference"
            )
    return updated, notes


def _git_info(root: Path) -> tuple[str | None, bool | None]:
    def run(*args: str) -> str | None:
        try:
            proc = subprocess.run(
                ["git", "-C", str(root), *args],
                check=False,
                capture_output=True,
                text=True,
            )
        except OSError:
            return None
        if proc.returncode != 0:
            return None
        return proc.stdout.strip()

    commit = run("rev-parse", "HEAD")
    status = run("status", "--porcelain")
    dirty = None if status is None else bool(status)
    return commit, dirty


def stage_bundle(
    repo_root: Path,
    out_dir: Path,
    *,
    agent_dest: str = DEFAULT_AGENT_DEST,
    test_dest: str = DEFAULT_TEST_DEST,
    docs_dest: str = DEFAULT_DOCS_DEST,
    dry_run: bool = False,
) -> dict[str, Any]:
    repo_root = repo_root.resolve()
    agent_dest = _validate_dest(agent_dest, "agent")
    test_dest = _validate_dest(test_dest, "test")
    docs_dest = _validate_dest(docs_dest, "docs")
    if len({agent_dest, test_dest, docs_dest}) != 3:
        raise BundleError("agent, test, and docs destinations must be distinct")

    for role, rel in SOURCES.items():
        src = repo_root / rel
        if not src.is_file():
            raise BundleError(f"missing source file for {role}: {src}")
    pr_body_src = repo_root / "packaging/harbor-pr/PR_BODY.md"
    if not pr_body_src.is_file():
        raise BundleError(f"missing PR body template: {pr_body_src}")

    agent_raw = (repo_root / SOURCES["agent"]).read_text(encoding="utf-8")
    test_raw = (repo_root / SOURCES["test"]).read_text(encoding="utf-8")
    docs_raw = (repo_root / SOURCES["docs"]).read_text(encoding="utf-8")
    pr_body = pr_body_src.read_text(encoding="utf-8")

    agent_text, agent_notes = transform_agent(agent_raw, agent_dest)
    test_text, test_notes = transform_test(test_raw, agent_dest)
    docs_text, docs_notes = transform_docs(docs_raw, agent_dest, test_dest)

    entries = [
        {
            "role": "agent",
            "source": SOURCES["agent"],
            "destination": agent_dest,
            "content": agent_text.encode("utf-8"),
            "transformations": agent_notes,
        },
        {
            "role": "test",
            "source": SOURCES["test"],
            "destination": test_dest,
            "content": test_text.encode("utf-8"),
            "transformations": test_notes,
        },
        {
            "role": "docs",
            "source": SOURCES["docs"],
            "destination": docs_dest,
            "content": docs_text.encode("utf-8"),
            "transformations": docs_notes,
        },
    ]

    commit, dirty = _git_info(repo_root)
    file_records: list[dict[str, Any]] = []
    for item in entries:
        file_records.append(
            {
                "role": item["role"],
                "source": item["source"],
                "destination": item["destination"],
                "bytes": len(item["content"]),
                "sha256": _sha256(item["content"]),
                "transformations": item["transformations"],
            }
        )

    manifest = {
        "schema_version": 1,
        "generated_by": "packaging/harbor-pr/stage_bundle.py",
        "source_commit": commit,
        "source_dirty": dirty,
        "files": file_records,
        "bundle_files": [
            "PR_BODY.md",
            "MANIFEST.txt",
            "PATCH_INSTRUCTIONS.md",
            "manifest.json",
        ],
        "live_pr_submitted": False,
    }

    module = _module_from_dest(agent_dest)
    bundle_files = {
        "PR_BODY.md": pr_body.encode("utf-8"),
        "MANIFEST.txt": _render_manifest_text(manifest, file_records).encode("utf-8"),
        "PATCH_INSTRUCTIONS.md": _render_patch_instructions(
            manifest, file_records, agent_dest, test_dest, docs_dest, module
        ).encode("utf-8"),
    }

    if dry_run:
        return {
            "out_dir": str(out_dir),
            "dry_run": True,
            "manifest": manifest,
            "files": file_records,
            "bundle_files": sorted(bundle_files),
            "previews": {k: len(v) for k, v in bundle_files.items()},
        }

    files_dir = out_dir / "files"
    if files_dir.exists():
        for child in sorted(files_dir.rglob("*"), reverse=True):
            if child.is_file() or child.is_symlink():
                child.unlink()
            elif child.is_dir():
                child.rmdir()
        files_dir.rmdir()
    for item in entries:
        target = files_dir / item["destination"]
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_bytes(item["content"])
    out_dir.mkdir(parents=True, exist_ok=True)
    for name, payload in bundle_files.items():
        (out_dir / name).write_bytes(payload)
    (out_dir / "manifest.json").write_text(
        json.dumps(manifest, indent=2, ensure_ascii=False) + "\n", encoding="utf-8"
    )
    return {
        "out_dir": str(out_dir),
        "dry_run": False,
        "manifest": manifest,
        "files": file_records,
        "bundle_files": sorted([*bundle_files, "manifest.json"]),
    }


def _render_manifest_text(manifest: dict[str, Any], records: list[dict[str, Any]]) -> str:
    lines = [
        "# Harbor upstream PR bundle manifest (schema 1)",
        f"# source commit: {manifest['source_commit'] or 'unknown'} (dirty: {manifest['source_dirty']})",
        "# columns: role\tdestination\tsource\tsha256\tbytes\ttransformations",
    ]
    for rec in records:
        transforms = "; ".join(rec["transformations"]) or "-"
        lines.append(
            "\t".join(
                [
                    rec["role"],
                    rec["destination"],
                    rec["source"],
                    rec["sha256"],
                    str(rec["bytes"]),
                    transforms,
                ]
            )
        )
    lines.append("")
    lines.append("# bundle files: " + ", ".join(manifest["bundle_files"]))
    lines.append("# upstream PR submitted: false")
    return "\n".join(lines) + "\n"


def _render_patch_instructions(
    manifest: dict[str, Any],
    records: list[dict[str, Any]],
    agent_dest: str,
    test_dest: str,
    docs_dest: str,
    module: str,
) -> str:
    commit = manifest["source_commit"] or "unknown"
    table = [
        "| Role | Forge source | Upstream destination | SHA-256 | Bytes |",
        "| --- | --- | --- | --- | ---: |",
    ]
    for rec in records:
        table.append(
            f"| {rec['role']} | `{rec['source']}` | `{rec['destination']}` | "
            f"`{rec['sha256']}` | {rec['bytes']} |"
        )
    transform_lines = []
    for rec in records:
        for note in rec["transformations"]:
            transform_lines.append(f"- `{rec['destination']}`: {note}")
    if not transform_lines:
        transform_lines.append("- (none)")

    test_cmd = test_dest[:-3].replace("/", ".") if test_dest.endswith(".py") else test_dest
    return f"""# Harbor upstream PR patch instructions

Bundle source commit: `{commit}` (dirty: `{manifest['source_dirty']}`). This bundle
only stages files locally; it has not opened an upstream PR or created a tag.

## 0. Preconditions (do not skip)

- Do **not** open the upstream PR until the live gates in
  `docs/eval-baselines/harbor-upstream-pr.md` section 3 are complete (real
  v1.1.0 scorecard and real ATIF sample). The bundle contains no benchmark
  scores; fill `PR_BODY.md` placeholders only with actual results.
- Confirm license/CLA/DCO requirements of `harbor-framework/harbor`.
- No binaries belong in the PR; only source, tests, and docs.

## 1. Create the branch in a Harbor fork

```bash
git clone https://github.com/<your-account>/harbor.git
cd harbor
git remote add upstream https://github.com/harbor-framework/harbor.git
git checkout -b feat/forge-agent
```

## 2. Copy the staged files into the Harbor checkout

From the repository root, copy everything under this bundle's `files/` directory
into the Harbor checkout root:

```bash
cp -R <bundle-dir>/files/. <harbor-checkout>/
git status --short
```

Expected staged files:

{chr(10).join(table)}

If Harbor's upstream layout differs, re-run
`python packaging/harbor-pr/stage_bundle.py --agent-dest ... --test-dest ... --docs-dest ...`
so imports and `_REPO_ROOT` depth stay consistent.

## 3. Transformations already applied by the staging helper

{chr(10).join(transform_lines)}

Notes:

- `{agent_dest}` resolves the default binary relative to the Harbor repository
  root (`bin/forge-linux-<arch>`). Harbor does not vendor Forge binaries; in
  practice pass `--ak binary_path=...` or set `FORGE_LINUX_BIN` when running
  the agent.
- `{docs_dest}` rewrites `eval.harbor.forge_agent` to `{module}`, replaces
  the Forge-repo `PYTHONPATH` commands and unit-test path with upstream-layout
  equivalents (`python -m pytest {test_dest} -q`), and drops Forge-only
  `eval.harbor`/`eval/harbor` references; Forge-specific benchmark scripts
  referenced later in the document live in the Forge repository.
- The test's mock patch target was rewritten to `{module}.read_forge_build_info`.

## 4. Validate locally

```bash
python -m compileall {agent_dest} {test_dest}
python -m unittest {test_cmd}
# or, if pytest is the upstream convention:
python -m pytest {test_dest} -q
```

Also run a real Harbor environment import check and a single-task smoke once
live credentials are available (see `docs/eval-baselines/harbor-upstream-pr.md`
section 2.3). Report the actual command output in the PR body.

## 5. Commit and open the PR

```bash
git add {agent_dest} {test_dest} {docs_dest}
git diff --cached --stat
git commit -m "Add Forge agent integration"
git push -u origin feat/forge-agent
```

Open the PR against `harbor-framework/harbor` using `PR_BODY.md` as the
description, replacing all `<...>` placeholders with real values. Keep the
pending live items listed until they are actually run.
"""


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        prog="stage_bundle.py",
        description="Stage the Forge Harbor adapter, tests, and docs into an upstream PR bundle.",
    )
    parser.add_argument(
        "--repo-root",
        default=str(repo_root_default()),
        help="Forge repository root (default: inferred from this script)",
    )
    parser.add_argument(
        "--out",
        default=None,
        help="Bundle output directory (default: <repo-root>/dist-release/harbor-pr)",
    )
    parser.add_argument("--agent-dest", default=DEFAULT_AGENT_DEST, help=f"default: {DEFAULT_AGENT_DEST}")
    parser.add_argument("--test-dest", default=DEFAULT_TEST_DEST, help=f"default: {DEFAULT_TEST_DEST}")
    parser.add_argument("--docs-dest", default=DEFAULT_DOCS_DEST, help=f"default: {DEFAULT_DOCS_DEST}")
    parser.add_argument(
        "--dry-run",
        action="store_true",
        help="Print the file manifest and transformations without writing files",
    )
    return parser


def main(argv: list[str] | None = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    repo_root = Path(args.repo_root)
    out_dir = Path(args.out) if args.out else repo_root / "dist-release" / "harbor-pr"
    try:
        result = stage_bundle(
            repo_root,
            out_dir,
            agent_dest=args.agent_dest,
            test_dest=args.test_dest,
            docs_dest=args.docs_dest,
            dry_run=args.dry_run,
        )
    except BundleError as exc:
        print(f"stage_bundle: {exc}", file=sys.stderr)
        return 1
    manifest = result["manifest"]
    prefix = "[dry-run] " if args.dry_run else ""
    print(f"{prefix}bundle: {result['out_dir']}")
    print(f"{prefix}source commit: {manifest['source_commit'] or 'unknown'} (dirty: {manifest['source_dirty']})")
    for rec in result["files"]:
        print(
            f"{prefix}{rec['role']}: {rec['source']} -> {rec['destination']} "
            f"({rec['bytes']} bytes, sha256 {rec['sha256'][:12]})"
        )
        for note in rec["transformations"]:
            print(f"{prefix}  - {note}")
    print(f"{prefix}bundle files: {', '.join(result['bundle_files'])}")
    if not args.dry_run:
        print("Upstream PR not submitted; see PATCH_INSTRUCTIONS.md and PR_BODY.md.")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
