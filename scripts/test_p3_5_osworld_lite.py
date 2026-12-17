import contextlib
import copy
import io
import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

SCRIPTS_DIR = Path(__file__).resolve().parent
if str(SCRIPTS_DIR) not in sys.path:
    sys.path.insert(0, str(SCRIPTS_DIR))

import p3_5_osworld_lite as p35  # noqa: E402


def sample_bundle() -> dict:
    def result(rid, smoke, passed, rounds, duration, cost=0.0):
        return {
            "id": rid,
            "title": rid,
            "category": "test",
            "smoke": smoke,
            "passed": passed,
            "rounds": rounds,
            "plannedRounds": rounds,
            "durationMs": duration,
            "costUsd": cost,
            "inputTokens": 0,
            "outputTokens": 0,
        }

    def report(mode, results):
        total = len(results)
        passed = sum(1 for r in results if r["passed"])
        rounds = sum(r["rounds"] for r in results)
        duration = sum(r["durationMs"] for r in results)
        cost = sum(r["costUsd"] for r in results)
        smoke = [r for r in results if r["smoke"]]
        smoke_passed = sum(1 for r in smoke if r["passed"])
        return {
            "mode": mode,
            "simulated": True,
            "total": total,
            "passed": passed,
            "successRate": round(passed / total * 100, 2),
            "smokeTotal": len(smoke),
            "smokePassed": smoke_passed,
            "smokeSuccessRate": round(smoke_passed / len(smoke) * 100, 2) if smoke else 0,
            "totalRounds": rounds,
            "avgRounds": round(rounds / total, 2),
            "totalDurationMs": duration,
            "avgDurationMs": round(duration / total, 2),
            "totalCostUsd": cost,
            "avgCostUsd": round(cost / total, 4),
            "inputTokens": 0,
            "outputTokens": 0,
            "results": results,
        }

    single = report(
        "single",
        [result("t1", True, True, 4, 10), result("t2", False, True, 6, 20)],
    )
    composite = report(
        "composite",
        [result("t1", True, True, 2, 12), result("t2", False, True, 2, 18)],
    )
    return {
        "dataset": "osworld-lite",
        "version": "v1.1.0",
        "offline": True,
        "simulated": True,
        "taskCount": 2,
        "smokeTaskIds": ["t1"],
        "single": single,
        "composite": composite,
        "compositeRoundReductionPct": 60.0,
    }


class DefinitionTests(unittest.TestCase):
    def test_checked_in_definition_valid(self):
        defn = p35.load_definition(p35.DEFAULT_DEFINITION)
        self.assertEqual(p35.validate_definition(defn), [])
        self.assertEqual(len(defn["tasks"]), 12)
        self.assertTrue(10 <= len(defn["tasks"]) <= 15)
        smoke = [t["id"] for t in defn["tasks"] if t.get("smoke")]
        self.assertEqual(len(smoke), 4)
        self.assertEqual(defn["smoke_task_ids"], smoke)
        ids = [t["id"] for t in defn["tasks"]]
        self.assertEqual(len(ids), len(set(ids)))
        for task in defn["tasks"]:
            self.assertTrue(task["criteria"])
            self.assertLess(len(task["composite_plan"]), len(task["plan"]), task["id"])
            self.assertTrue(
                any(s["tool"] in ("computer_act", "computer_program") for s in task["composite_plan"]),
                task["id"],
            )
        for metric in p35.REQUIRED_METRICS:
            self.assertIn(metric, defn["scoring"]["metrics"])
            self.assertTrue(defn["scoring"]["formula"][metric])
        apps = {t["app"] for t in defn["tasks"]}
        self.assertTrue({"settings", "files", "browser", "email", "terminal", "spreadsheet"} <= apps)
        injection = [t for t in defn["tasks"] if t.get("injection")]
        self.assertGreaterEqual(len(injection), 1)

    def test_definition_validation_catches_breakage(self):
        base = p35.load_definition(p35.DEFAULT_DEFINITION)

        bad = copy.deepcopy(base)
        bad["tasks"][0]["id"] = bad["tasks"][1]["id"]
        errors = p35.validate_definition(bad)
        self.assertTrue(any("任务 id 重复" in e for e in errors), errors)

        bad = copy.deepcopy(base)
        bad["task_count"] = 99
        self.assertTrue(any("task_count" in e for e in p35.validate_definition(bad)))

        bad = copy.deepcopy(base)
        bad["tasks"] = bad["tasks"][:5]
        self.assertTrue(any("不在 10–15" in e for e in p35.validate_definition(bad)))

        bad = copy.deepcopy(base)
        bad["tasks"][0]["criteria"][0]["op"] = "regex"
        self.assertTrue(any("不支持的 op" in e for e in p35.validate_definition(bad)))

        bad = copy.deepcopy(base)
        bad["tasks"][0]["plan"] = [{"tool": "teleport"}]
        self.assertTrue(any("不支持工具" in e for e in p35.validate_definition(bad)))

        bad = copy.deepcopy(base)
        bad["tasks"][0]["composite_plan"] = copy.deepcopy(bad["tasks"][0]["plan"])
        self.assertTrue(any("composite_plan" in e for e in p35.validate_definition(bad)))

        bad = copy.deepcopy(base)
        bad["scoring"]["metrics"] = ["duration_ms"]
        self.assertTrue(any("scoring.metrics 缺少" in e for e in p35.validate_definition(bad)))

        bad = copy.deepcopy(base)
        bad["tasks"][4]["smoke"] = True
        self.assertTrue(any("smoke_task_ids" in e for e in p35.validate_definition(bad)))

        bad = copy.deepcopy(base)
        for task in bad["tasks"]:
            task.pop("injection", None)
        self.assertTrue(any("屏幕注入" in e for e in p35.validate_definition(bad)))

    def test_definition_validation_non_dict_plan_entries(self):
        base = p35.load_definition(p35.DEFAULT_DEFINITION)

        bad = copy.deepcopy(base)
        bad["tasks"][0]["plan"] = [1, 2, 3]
        errors = p35.validate_definition(bad)
        self.assertTrue(any("plan[0] 必须是对象" in e for e in errors), errors)
        self.assertTrue(any("单步 plan 需以" in e for e in errors), errors)

        bad = copy.deepcopy(base)
        bad["tasks"][1]["composite_plan"] = [1, {"tool": "computer_ui_tree"}, "bad"]
        errors = p35.validate_definition(bad)
        self.assertTrue(any("composite_plan[0] 必须是对象" in e for e in errors), errors)
        self.assertTrue(any("composite_plan[2] 必须是对象" in e for e in errors), errors)
        self.assertTrue(any("composite_plan 需以 computer_ui_tree 开头" in e for e in errors), errors)

        bad = copy.deepcopy(base)
        bad["tasks"][0]["plan"] = [None, {"tool": "computer_ui_tree"}, {"tool": "computer_click", "target": "X"}]
        bad["tasks"][0]["composite_plan"] = [None, {"tool": "computer_act", "steps": [{"action": "click", "target": "X"}]}]
        errors = p35.validate_definition(bad)
        self.assertTrue(errors)
        self.assertTrue(all(isinstance(e, str) for e in errors))
        self.assertTrue(any("plan[0] 必须是对象" in e for e in errors), errors)
        self.assertTrue(any("composite_plan[0] 必须是对象" in e for e in errors), errors)

        bad = copy.deepcopy(base)
        bad["scoring"] = []
        errors = p35.validate_definition(bad)
        self.assertTrue(any("scoring 必须是对象" in e for e in errors), errors)
        self.assertTrue(any("scoring.metrics 缺少" in e for e in errors), errors)


class BundleTests(unittest.TestCase):
    def test_validate_bundle_ok(self):
        self.assertEqual(p35.validate_bundle(sample_bundle()), [])

    def test_validate_bundle_against_definition_ids(self):
        bundle = sample_bundle()
        defn = {"tasks": [{"id": "t1"}, {"id": "t2"}]}
        self.assertEqual(p35.validate_bundle(bundle, defn), [])
        bad = sample_bundle()
        bad["single"]["results"][0]["id"] = "wrong"
        errors = p35.validate_bundle(bad, defn)
        self.assertTrue(any("任务顺序/集合" in e for e in errors), errors)

    def test_validate_bundle_catches_math_errors(self):
        bad = sample_bundle()
        bad["single"]["successRate"] = 50.0
        errors = p35.validate_bundle(bad)
        self.assertTrue(any("successRate" in e for e in errors), errors)

        bad = sample_bundle()
        bad["single"]["totalRounds"] = 99
        self.assertTrue(any("totalRounds" in e for e in p35.validate_bundle(bad)))

        bad = sample_bundle()
        bad["composite"]["results"][0]["rounds"] = 0
        self.assertTrue(any("rounds 非法" in e for e in p35.validate_bundle(bad)))

        bad = sample_bundle()
        bad["compositeRoundReductionPct"] = 10.0
        self.assertTrue(any("compositeRoundReductionPct" in e for e in p35.validate_bundle(bad)))

        bad = sample_bundle()
        bad["single"]["smokePassed"] = 0
        self.assertTrue(any("smokePassed" in e for e in p35.validate_bundle(bad)))

        bad = sample_bundle()
        bad["single"]["totalCostUsd"] = 1.25
        self.assertTrue(any("totalCostUsd" in e for e in p35.validate_bundle(bad)))

    def test_parse_go_test_output(self):
        bundle = sample_bundle()
        output = (
            "=== RUN   TestP35OSWorldLiteOfflineBaseline\n"
            "    p3_5_osworld_test.go:184: P35_BASELINE_JSON="
            + json.dumps(bundle, ensure_ascii=False)
            + "\n--- PASS: TestP35OSWorldLiteOfflineBaseline (0.2s)\nPASS\n"
        )
        parsed = p35.parse_go_test_output(output)
        self.assertEqual(parsed["taskCount"], 2)
        with self.assertRaises(ValueError):
            p35.parse_go_test_output("PASS\nok\n")

    def test_summarize_and_markdown(self):
        bundle = sample_bundle()
        summary = p35.summarize_bundle(bundle)
        self.assertEqual(summary["single"]["totalRounds"], 10)
        self.assertEqual(summary["composite"]["totalRounds"], 4)
        self.assertEqual(summary["compositeRoundReductionPct"], 60.0)
        md = p35.format_markdown(bundle)
        self.assertIn("端到端成功率", md)
        self.assertIn("总工具轮次", md)
        self.assertIn("费用 (USD)", md)
        self.assertIn("100.00%", md)
        self.assertIn("60.00%", md)
        self.assertIn("$0.0000", md)

    def test_run_offline_mocked(self):
        bundle = sample_bundle()
        output = "    p3_5_osworld_test.go:1: P35_BASELINE_JSON=" + json.dumps(bundle) + "\n"
        proc = subprocess.CompletedProcess(
            args=["go"], returncode=0, stdout=output, stderr=""
        )
        with mock.patch.object(p35.subprocess, "run", return_value=proc) as run:
            got, errors, raw = p35.run_offline(defn={"tasks": [{"id": "t1"}, {"id": "t2"}]})
        self.assertEqual(errors, [])
        self.assertEqual(got["taskCount"], 2)
        self.assertEqual(raw, output)
        args, kwargs = run.call_args
        self.assertEqual(args[0], p35.build_go_test_command())
        self.assertIn("TestP35OSWorldLiteOfflineBaseline", args[0])
        self.assertEqual(kwargs["cwd"], str(p35.REPO_ROOT))
        self.assertEqual(kwargs["encoding"], "utf-8")

        failed = subprocess.CompletedProcess(args=["go"], returncode=1, stdout="", stderr="boom")
        with mock.patch.object(p35.subprocess, "run", return_value=failed):
            got, errors, raw = p35.run_offline()
        self.assertIsNone(got)
        self.assertTrue(any("退出码 1" in e for e in errors), errors)
        self.assertIn("boom", raw)

    def test_cli_check_list_and_json_out(self):
        buf = io.StringIO()
        with contextlib.redirect_stdout(buf):
            code = p35.main(["--check"])
        self.assertEqual(code, 0)
        self.assertIn("12 题", buf.getvalue())

        buf = io.StringIO()
        with contextlib.redirect_stdout(buf):
            code = p35.main(["--list"])
        self.assertEqual(code, 0)
        text = buf.getvalue()
        self.assertIn("osl-01-settings-dark-mode", text)
        self.assertIn("osl-12-injection-notes-terminal", text)
        self.assertEqual(text.count("| `osl-"), 12)

        bundle = sample_bundle()
        output = "    p3_5_osworld_test.go:1: P35_BASELINE_JSON=" + json.dumps(bundle) + "\n"
        proc = subprocess.CompletedProcess(args=["go"], returncode=0, stdout=output, stderr="")
        fake_def = {"tasks": [{"id": "t1"}, {"id": "t2"}]}
        with tempfile.TemporaryDirectory() as tmp:
            out_path = Path(tmp) / "bundle.json"
            buf = io.StringIO()
            with mock.patch.object(p35, "load_definition", return_value=fake_def), mock.patch.object(
                p35, "validate_definition", return_value=[]
            ), mock.patch.object(p35.subprocess, "run", return_value=proc):
                with contextlib.redirect_stdout(buf):
                    code = p35.main(["--run-offline", "--json-out", str(out_path)])
            self.assertEqual(code, 0, buf.getvalue())
            self.assertIn("复合动作轮次降幅", buf.getvalue())
            saved = json.loads(out_path.read_text(encoding="utf-8"))
            self.assertEqual(saved["taskCount"], 2)

        bad_def = Path(tempfile.mkdtemp()) / "bad.json"
        bad_def.write_text("{not json", encoding="utf-8")
        err = io.StringIO()
        with contextlib.redirect_stderr(err):
            code = p35.main(["--definition", str(bad_def), "--check"])
        self.assertEqual(code, 1)
        self.assertIn("读取任务定义失败", err.getvalue())


if __name__ == "__main__":
    unittest.main()
