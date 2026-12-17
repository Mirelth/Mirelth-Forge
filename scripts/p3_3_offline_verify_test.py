import contextlib
import io
import json
import struct
import sys
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest import mock

SCRIPTS_DIR = Path(__file__).resolve().parent
if str(SCRIPTS_DIR) not in sys.path:
    sys.path.insert(0, str(SCRIPTS_DIR))

import harbor_eval_common as common  # noqa: E402
import p3_3_offline_verify as p33  # noqa: E402


def make_elf64(*, machine=62, ph_types=(1,)) -> bytes:
    phnum = len(ph_types)
    phentsize = 56
    phoff = 64
    header = bytearray(64)
    header[0:4] = b"\x7fELF"
    header[4] = 2  # ELFCLASS64
    header[5] = 1  # little endian
    header[6] = 1
    struct.pack_into("<HH", header, 16, 2, machine)  # ET_EXEC, e_machine
    struct.pack_into("<Q", header, 32, phoff)
    struct.pack_into("<HH", header, 54, phentsize, phnum)
    body = bytearray()
    for p_type in ph_types:
        ph = bytearray(phentsize)
        struct.pack_into("<I", ph, 0, p_type)
        body.extend(ph)
    return bytes(header) + bytes(body)


def go_info_output(revision="a" * 40, **overrides) -> str:
    settings = {
        "GOOS": "linux",
        "GOARCH": "amd64",
        "CGO_ENABLED": "0",
        "-trimpath": "true",
        "vcs.revision": revision,
        "vcs.modified": "false",
    }
    settings.update(overrides)
    lines = ["/tmp/forge-linux-amd64: go1.27.4"]
    for key, value in settings.items():
        if value is None:
            continue
        lines.append(f"\tbuild\t{key}={value}")
    return "\n".join(lines) + "\n"


class ElfTests(unittest.TestCase):
    def test_static_and_dynamic_elf_detection(self):
        with tempfile.TemporaryDirectory() as tmp:
            static_path = Path(tmp) / "static"
            static_path.write_bytes(make_elf64(machine=62, ph_types=(1, 4)))
            info = p33.inspect_elf(static_path)
            self.assertTrue(info["is_elf"])
            self.assertTrue(info["static"])
            self.assertEqual(info["machine"], "x86_64")
            self.assertEqual(info["class"], "ELF64")
            self.assertFalse(info["has_interp"])

            dyn_path = Path(tmp) / "dyn"
            dyn_path.write_bytes(make_elf64(machine=183, ph_types=(1, 3)))
            info = p33.inspect_elf(dyn_path)
            self.assertFalse(info["static"])
            self.assertTrue(info["has_interp"])
            self.assertEqual(info["machine"], "aarch64")

            pe_path = Path(tmp) / "pe.exe"
            pe_path.write_bytes(b"MZ" + b"\x00" * 64)
            self.assertFalse(p33.inspect_elf(pe_path)["is_elf"])


class BinaryVerificationTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.binary = self.root / "forge-linux-amd64"
        self.binary.write_bytes(make_elf64())
        self.rev = "a" * 40

    def _gate(self, binary):
        return {
            "path": str(binary),
            "revision": self.rev,
            "revision_short": self.rev[:12],
            "modified": False,
            "version": None,
            "version_check": "deferred to container install (binary not runnable on this host)",
        }

    def test_valid_binary_passes(self):
        result = p33.verify_release_binary(
            self.binary,
            repo_root=self.root,
            runner=lambda cmd: (0, go_info_output(self.rev), ""),
            gate=self._gate,
        )
        self.assertTrue(result["ok"], result["errors"])
        self.assertTrue(result["elf"]["static"])
        self.assertEqual(result["build_info"]["GOOS"], "linux")
        self.assertTrue(any("版本号检查延后" in w for w in result["warnings"]))

    def test_missing_binary_fails(self):
        result = p33.verify_release_binary(
            self.root / "nope",
            repo_root=self.root,
            runner=lambda cmd: (0, "", ""),
            gate=self._gate,
        )
        self.assertFalse(result["ok"])
        self.assertTrue(any("不存在" in e for e in result["errors"]))

    def test_non_static_and_dirty_fail(self):
        dyn = self.root / "forge-linux-amd64"
        dyn.write_bytes(make_elf64(ph_types=(1, 3)))
        result = p33.verify_release_binary(
            dyn,
            repo_root=self.root,
            runner=lambda cmd: (0, go_info_output(self.rev, **{"vcs.modified": "true"}), ""),
            gate=self._gate,
        )
        self.assertFalse(result["ok"])
        self.assertTrue(any("静态链接" in e for e in result["errors"]))
        self.assertTrue(any("vcs.modified" in e for e in result["errors"]))

    def test_cgo_enabled_and_wrong_goos_fail(self):
        result = p33.verify_release_binary(
            self.binary,
            repo_root=self.root,
            runner=lambda cmd: (
                0,
                go_info_output(self.rev, GOOS="windows", CGO_ENABLED="1"),
                "",
            ),
            gate=self._gate,
        )
        self.assertFalse(result["ok"])
        self.assertTrue(any("GOOS" in e for e in result["errors"]))
        self.assertTrue(any("CGO_ENABLED" in e for e in result["errors"]))

    def test_gate_error_is_reported(self):
        def bad_gate(binary):
            raise common.ForgeBinaryValidationError("commit mismatch")

        result = p33.verify_release_binary(
            self.binary,
            repo_root=self.root,
            runner=lambda cmd: (0, go_info_output(self.rev), ""),
            gate=bad_gate,
        )
        self.assertFalse(result["ok"])
        self.assertIn("commit mismatch", result["gate_error"])


class L2PlanTests(unittest.TestCase):
    def test_release_plan_policy_checks(self):
        plan = p33.verify_l2_plan(
            model="openai/test-model",
            binary_path="bin/forge-linux-amd64",
            repo_root=common.REPO_ROOT,
            expected_version="1.1.0",
            expected_commit="b" * 40,
            job_name="release-v1.1.0",
        )
        self.assertTrue(plan["ok"], plan["errors"])
        names = {c["name"] for c in plan["checks"]}
        for required in (
            "dataset",
            "max_turns",
            "timeout_1.0x",
            "job_name",
            "binary_pinned",
            "commit_pinned",
            "expected_version",
            "task_count",
            "tool_profile_headless",
            "atif_export",
        ):
            self.assertIn(required, names)
        cmd = plan["command"]
        self.assertIn("--ak", cmd)
        self.assertIn("max_turns=128", cmd)
        self.assertIn("expected_version=1.1.0", cmd)
        self.assertIn("expected_commit=" + "b" * 40, cmd)
        self.assertEqual(plan["expected_tasks"], 89)
        self.assertEqual(plan["baseline"]["tasks"], 89)
        self.assertEqual(plan["baseline"]["passed"], 62)
        self.assertAlmostEqual(plan["baseline"]["cost_usd"], 21.58)

    def test_plan_without_expected_version_omits_check(self):
        plan = p33.verify_l2_plan(
            model="openai/test-model",
            binary_path="bin/forge-linux-amd64",
            repo_root=common.REPO_ROOT,
            expected_commit="c" * 40,
        )
        names = {c["name"] for c in plan["checks"]}
        self.assertNotIn("expected_version", names)
        self.assertIn("version_gate_plumbing", names)
        self.assertTrue(plan["ok"], plan["errors"])


class AcceptanceTests(unittest.TestCase):
    def test_acceptance_pass(self):
        result = p33.evaluate_release_acceptance(
            {
                "passed": 72,
                "total": 89,
                "cost_usd": 9.5,
                "cache_tokens": 1000,
                "atif_valid_ratio": 1.0,
            }
        )
        self.assertTrue(result["accepted"], result["checks"])
        self.assertEqual(result["pass_rate_pct"], 80.9)
        self.assertGreater(result["cost_reduction_pct"], 50.0)

    def test_71_of_89_is_below_strict_80_percent(self):
        result = p33.evaluate_release_acceptance(
            {
                "passed": 71,
                "total": 89,
                "cost_usd": 9.0,
                "cache_tokens": 500,
                "atif_valid_ratio": 1.0,
            }
        )
        self.assertFalse(result["accepted"])
        self.assertFalse(result["checks"]["pass_rate"]["ok"])
        self.assertTrue(result["checks"]["roadmap_floor"]["ok"])
        self.assertIn("72/89", result["checks"]["roadmap_floor"]["detail"])
        self.assertEqual(result["pass_rate_pct"], 79.78)

    def test_each_gate_rejects_bad_metric(self):
        base_metrics = {
            "passed": 72,
            "total": 89,
            "cost_usd": 9.5,
            "cache_tokens": 100,
            "atif_valid_ratio": 1.0,
        }
        cases = {
            "cache_tokens": dict(base_metrics, cache_tokens=0),
            "cost_usd": dict(base_metrics, cost_usd=10.5),
            "atif": dict(base_metrics, atif_valid_ratio=0.99),
            "total_tasks": dict(base_metrics, total=88, passed=71),
            "pass_rate": dict(base_metrics, passed=70),
        }
        for check_name, metrics in cases.items():
            result = p33.evaluate_release_acceptance(metrics)
            self.assertFalse(result["accepted"], check_name)
            self.assertFalse(result["checks"][check_name]["ok"], check_name)
        # Cost reduction below 50% is also rejected even if cost <= $10.
        cheap = p33.evaluate_release_acceptance(
            dict(base_metrics, cost_usd=9.5),
            baseline={"tasks": 89, "cost_usd": 18.0, "passed": 62, "cache_tokens": 0},
        )
        self.assertFalse(cheap["checks"]["cost_usd"]["ok"])
        self.assertFalse(cheap["accepted"])

    def test_boundary_values_pass(self):
        baseline = {"tasks": 10, "cost_usd": 20.0, "passed": 6, "cache_tokens": 0}
        result = p33.evaluate_release_acceptance(
            {
                "passed": 8,
                "total": 10,
                "cost_usd": 10.0,
                "cache_tokens": 1,
                "atif_valid_ratio": 1.0,
            },
            baseline=baseline,
        )
        self.assertTrue(result["accepted"], result["checks"])
        self.assertEqual(result["pass_rate_pct"], 80.0)
        self.assertEqual(result["cost_reduction_pct"], 50.0)


class BuildScriptTests(unittest.TestCase):
    def test_missing_bash_reports_error(self):
        with mock.patch.object(p33.shutil, "which", return_value=None):
            result = p33.run_build_script(common.REPO_ROOT)
        self.assertFalse(result["ok"])
        self.assertIn("bash", result["error"])

    def test_runner_success(self):
        with mock.patch.object(p33.shutil, "which", return_value="/bin/bash"):
            result = p33.run_build_script(
                common.REPO_ROOT,
                runner=lambda cmd, cwd: SimpleNamespace(returncode=0, stdout="Built", stderr=""),
            )
        self.assertTrue(result["ok"])
        self.assertEqual(result["exit_code"], 0)
        self.assertIn("Built", result["output"])
        self.assertEqual(result["command"][0], "/bin/bash")
        self.assertIsNotNone(result["elapsed_sec"])

    def test_runner_failure(self):
        with mock.patch.object(p33.shutil, "which", return_value="/bin/bash"):
            result = p33.run_build_script(
                common.REPO_ROOT,
                runner=lambda cmd, cwd: SimpleNamespace(returncode=2, stdout="", stderr="boom"),
            )
        self.assertFalse(result["ok"])
        self.assertIn("boom", result["output"])


class CliTests(unittest.TestCase):
    def test_main_verify_writes_payload(self):
        binary = {"ok": True, "errors": [], "warnings": [], "elf": {}, "build_info": {}, "binary": "b", "size_bytes": 1, "identity": None}
        plan = {"ok": True, "checks": [], "command": ["harbor"], "baseline": {"tasks": 89, "passed": 62, "cost_usd": 21.58, "cache_tokens": 0}}
        probe = {"live_ready": False, "blockers": ["Docker daemon 不可用"], "warnings": []}
        with tempfile.TemporaryDirectory() as tmp:
            out = Path(tmp) / "p33.json"
            with mock.patch.object(p33, "verify_release_binary", return_value=binary), mock.patch.object(
                p33, "verify_l2_plan", return_value=plan
            ), mock.patch.object(p33.p32, "probe_environment", return_value=probe):
                buf = io.StringIO()
                with contextlib.redirect_stdout(buf):
                    code = p33.main(["--verify", "--json-out", str(out)])
            self.assertEqual(code, 0)
            payload = json.loads(out.read_text(encoding="utf-8"))
            self.assertEqual(payload["tier"], "P3-3")
            self.assertIsNone(payload["live_metrics"])
            self.assertIn("Docker daemon", buf.getvalue())

    def test_require_live_returns_nonzero_when_blocked(self):
        binary = {"ok": True, "errors": [], "warnings": [], "elf": {}, "build_info": {}, "binary": "b", "size_bytes": 1, "identity": None}
        plan = {"ok": True, "checks": [], "command": ["harbor"], "baseline": {"tasks": 89, "passed": 62, "cost_usd": 21.58, "cache_tokens": 0}}
        probe = {"live_ready": False, "blockers": ["blocked"], "warnings": []}
        with mock.patch.object(p33, "verify_release_binary", return_value=binary), mock.patch.object(
            p33, "verify_l2_plan", return_value=plan
        ), mock.patch.object(p33.p32, "probe_environment", return_value=probe):
            with contextlib.redirect_stdout(io.StringIO()):
                self.assertEqual(p33.main(["--verify", "--require-live"]), 1)


if __name__ == "__main__":
    unittest.main()
