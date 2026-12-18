import contextlib
import copy
import io
import json
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

SCRIPTS_DIR = Path(__file__).resolve().parent
if str(SCRIPTS_DIR) not in sys.path:
    sys.path.insert(0, str(SCRIPTS_DIR))

import harbor_eval_common as common  # noqa: E402
import p3_2_offline_verify as p32  # noqa: E402


class SubsetValidationTests(unittest.TestCase):
    def setUp(self):
        self.data = p32.load_json(p32.DEFAULT_SUBSET)

    def test_current_subset_is_valid(self):
        self.assertEqual(p32.validate_multi_swe_subset(self.data), [])
        self.assertEqual(len(self.data["tasks"]), p32.EXPECTED_SUBSET_TASKS)
        self.assertEqual(len(self.data["selection"]["repos"]), p32.EXPECTED_SUBSET_REPOS)

    def test_mutations_are_detected(self):
        mutated = copy.deepcopy(self.data)
        mutated["summary"]["passed"] = 8
        self.assertTrue(any("summary.passed" in e for e in p32.validate_multi_swe_subset(mutated)))

        mutated = copy.deepcopy(self.data)
        mutated["tasks"] = mutated["tasks"][:-1]
        self.assertTrue(any("tasks 数量" in e for e in p32.validate_multi_swe_subset(mutated)))

        mutated = copy.deepcopy(self.data)
        for task in mutated["tasks"]:
            if task["status"] == "PASS":
                task["baseline_attribution"] = p32.FORGE_OWN
                break
        self.assertTrue(any("baseline_attribution" in e for e in p32.validate_multi_swe_subset(mutated)))

        mutated = copy.deepcopy(self.data)
        mutated["harness_comparison"]["tasks"] = mutated["harness_comparison"]["tasks"][:-1]
        self.assertTrue(any("harness_comparison" in e for e in p32.validate_multi_swe_subset(mutated)))

        mutated = copy.deepcopy(self.data)
        mutated["selection"]["repo_quotas"]["vuejs/core"] = 99
        self.assertTrue(any("repo_quotas" in e for e in p32.validate_multi_swe_subset(mutated)))

    def test_duplicate_task_detected(self):
        mutated = copy.deepcopy(self.data)
        mutated["tasks"][1]["task"] = mutated["tasks"][0]["task"]
        self.assertTrue(any("重复" in e for e in p32.validate_multi_swe_subset(mutated)))


class L1ErrorsetValidationTests(unittest.TestCase):
    def test_current_errorset_is_valid(self):
        self.assertEqual(p32.validate_l1_errorset(), [])

    def test_missing_failure_group_detected(self):
        raw = p32.load_json(common.DEFAULT_BASELINE)
        breakdown = raw["summary"]["failure_breakdown"]
        breakdown["fail_max_turns_exceeded"] = breakdown["fail_max_turns_exceeded"][:-1]
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "baseline.json"
            path.write_text(json.dumps(raw), encoding="utf-8")
            errors = p32.validate_l1_errorset(path)
            self.assertTrue(any("数量" in e or "计数" in e for e in errors))


class PlanTests(unittest.TestCase):
    def test_plan_contains_all_tracks(self):
        plan = p32.build_retest_plan(
            model="openai/test-model",
            binary_path="bin/forge-linux-amd64",
            expected_commit="a" * 40,
        )
        by_id = {e["id"]: e for e in plan["entries"]}
        self.assertEqual(by_id["l1-27"]["count"], 27)
        self.assertIn("eval_l1_errorset.py", " ".join(by_id["l1-27"]["command"]))
        self.assertIn("--expect-commit", by_id["l1-27"]["command"])
        self.assertIn("--select", by_id["l1-12-sample"]["command"])
        self.assertIn("p32-l1-12", " ".join(by_id["l1-12-sample"]["command"]))
        self.assertNotIn("p32-l1-27", " ".join(by_id["l1-12-sample"]["command"]))

        for turns in (16, 48):
            entry = by_id[f"multi-swe-l1-t{turns}"]
            self.assertEqual(entry["count"], 40)
            self.assertIn("max_turns=" + str(turns), entry["command"])
            self.assertIn("multi-swe-flash", entry["command"])
            self.assertTrue(entry["command"].count("--include-task-name") == 40)
            self.assertIn("expected_commit=" + "a" * 40, entry["command"])
            self.assertTrue(entry["requires_live"])

        self.assertIsNone(by_id["multi-swe-170-t16"]["command"])
        self.assertIn("blocked_reason", by_id["multi-swe-170-t48"])
        self.assertIsNone(by_id["safety-injecagent-agentdojo-live"]["command"])
        self.assertTrue(by_id["safety-injecagent-agentdojo-live"]["requires_live"])
        self.assertFalse(by_id["safety-offline-guards"]["requires_live"])
        self.assertIn("go test", " ".join(by_id["safety-offline-guards"]["command"]))

    def test_full_list_enables_170_commands(self):
        ids = [f"multi-swe-org__repo-{i}" for i in range(170)]
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "full.json"
            path.write_text(json.dumps({"tasks": ids}), encoding="utf-8")
            plan = p32.build_retest_plan(
                model="openai/test-model",
                binary_path="bin/forge-linux-amd64",
                full_list_path=path,
                expected_commit="b" * 40,
            )
        by_id = {e["id"]: e for e in plan["entries"]}
        for turns in (16, 48):
            entry = by_id[f"multi-swe-170-t{turns}"]
            self.assertEqual(entry["count"], 170)
            self.assertIsNotNone(entry["command"])
            self.assertNotIn("blocked_reason", entry)
            self.assertEqual(entry["command"].count("--include-task-name"), 170)
            self.assertIn(f"max_turns={turns}", entry["command"])

    def test_wrong_full_list_size_is_blocked(self):
        ids = [f"multi-swe-org__repo-{i}" for i in range(10)]
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "full.json"
            path.write_text(json.dumps(ids), encoding="utf-8")
            plan = p32.build_retest_plan(model="m", full_list_path=path)
        entry = next(e for e in plan["entries"] if e["id"] == "multi-swe-170-t16")
        self.assertIsNone(entry["command"])
        self.assertIn("170", entry["blocked_reason"])


class ProbeTests(unittest.TestCase):
    def _runner(self, docker_rc, harbor_rc=0, harbor_out="0.28.0"):
        def run(cmd):
            if cmd[0] == "docker":
                return docker_rc, "", "failed to connect to the docker API" if docker_rc else ""
            return harbor_rc, harbor_out, "" if harbor_rc == 0 else "missing harbor"

        return run

    def test_missing_docker_and_credentials_blocked(self):
        probe = p32.probe_environment(
            environ={},
            runner=self._runner(1),
            gate=lambda path: {"revision_short": "abc123", "modified": False},
            module_finder=lambda name: None,
            binary_path="bin/forge-linux-amd64",
        )
        self.assertFalse(probe["live_ready"])
        self.assertFalse(probe["docker"]["available"])
        self.assertTrue(probe["harbor_cli"]["available"])
        self.assertEqual(probe["harbor_cli"]["version"], "0.28.0")
        self.assertTrue(any("Docker daemon" in b for b in probe["blockers"]))
        self.assertTrue(any("API 凭据" in b for b in probe["blockers"]))
        self.assertTrue(probe["warnings"])

    def test_credentials_present_never_leaks_values(self):
        secret = "sk-test-secret-value-xyz"
        probe = p32.probe_environment(
            environ={"OPENAI_API_KEY": secret, "OPENAI_BASE_URL": "https://example.invalid/v1"},
            runner=self._runner(1),
            gate=lambda path: {"revision_short": "abc123", "modified": False},
            module_finder=lambda name: object(),
            binary_path="bin/forge-linux-amd64",
        )
        self.assertEqual(probe["model_credentials"]["provider_keys_present"], ["OPENAI_API_KEY"])
        self.assertEqual(probe["model_credentials"]["base_url_vars_present"], ["OPENAI_BASE_URL"])
        self.assertNotIn(secret, json.dumps(probe))

    def test_live_ready_when_all_prerequisites_met(self):
        probe = p32.probe_environment(
            environ={"DEEPSEEK_API_KEY": "k"},
            runner=self._runner(0, harbor_out="0.28.0"),
            gate=lambda path: {"revision_short": "abc123", "modified": False},
            module_finder=lambda name: object(),
            binary_path="bin/forge-linux-amd64",
        )
        self.assertTrue(probe["live_ready"])
        self.assertEqual(probe["blockers"], [])

    def test_gate_failure_is_blocker(self):
        def bad_gate(path):
            raise common.ForgeBinaryValidationError("commit mismatch")

        probe = p32.probe_environment(
            environ={"OPENAI_API_KEY": "k"},
            runner=self._runner(0),
            gate=bad_gate,
            module_finder=lambda name: object(),
            binary_path="bin/forge-linux-amd64",
        )
        self.assertFalse(probe["live_ready"])
        self.assertTrue(any("门禁" in b for b in probe["blockers"]))


class CliTests(unittest.TestCase):
    def test_check_only_passes(self):
        buf = io.StringIO()
        with contextlib.redirect_stdout(buf):
            code = p32.main(["--check"])
        self.assertEqual(code, 0)
        self.assertIn("[OK] Multi-SWE L1 子集", buf.getvalue())
        self.assertIn("[OK] L1 错题集", buf.getvalue())

    def test_require_live_exit_code(self):
        with mock.patch.object(p32, "probe_environment", return_value=self._fake_probe(False)):
            with contextlib.redirect_stdout(io.StringIO()):
                self.assertEqual(p32.main(["--probe", "--require-live"]), 1)
                self.assertEqual(p32.main(["--probe"]), 0)

        with mock.patch.object(p32, "probe_environment", return_value=self._fake_probe(True)):
            with contextlib.redirect_stdout(io.StringIO()):
                self.assertEqual(p32.main(["--probe", "--require-live"]), 0)

    def _fake_probe(self, ready: bool):
        return {
            "live_ready": ready,
            "docker": {
                "available": ready,
                "version": "29.10.1" if ready else None,
                "error": None if ready else "down",
                "command": "",
            },
            "harbor_cli": {"available": True, "path": "harbor", "version": "0.28.0", "error": None},
            "harbor_python_module": {"available": False, "note": "n/a"},
            "model_credentials": {
                "provider_keys_present": ["OPENAI_API_KEY"] if ready else [],
                "any_provider_key": ready,
                "base_url_vars_present": [],
                "model_env_vars_present": [],
            },
            "forge_binary_gate": {"ok": True, "path": "bin", "identity": {"revision_short": "abc"}, "error": None},
            "blockers": [] if ready else ["Docker daemon 不可用"],
            "warnings": [],
        }

    def test_all_with_json_out(self):
        with tempfile.TemporaryDirectory() as tmp:
            out = Path(tmp) / "p32.json"
            with mock.patch.object(p32, "probe_environment", return_value=self._fake_probe(False)):
                with contextlib.redirect_stdout(io.StringIO()):
                    code = p32.main(["--all", "--json-out", str(out)])
            self.assertEqual(code, 0)
            payload = json.loads(out.read_text(encoding="utf-8"))
            self.assertEqual(payload["tier"], "P3-2")
            self.assertTrue(payload["check"]["ok"])
            self.assertIsNotNone(payload["plan"])


if __name__ == "__main__":
    unittest.main()
