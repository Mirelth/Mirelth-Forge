import contextlib
import io
import json
import sys
import tempfile
import unittest
from pathlib import Path

SCRIPTS_DIR = Path(__file__).resolve().parent
if str(SCRIPTS_DIR) not in sys.path:
    sys.path.insert(0, str(SCRIPTS_DIR))

import eval_multi_swe_l1 as multi_swe  # noqa: E402
import eval_toolcall_sampling as sampling  # noqa: E402


def _write(path: Path, payload) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    if isinstance(payload, str):
        path.write_text(payload, encoding="utf-8")
    else:
        path.write_text(json.dumps(payload), encoding="utf-8")


def _atif(mutating: bool, tool_errors: int = 0) -> dict:
    tool = "write_file" if mutating else "read_file"
    return {
        "schema_version": "ATIF-v1.5",
        "steps": [
            {
                "source": "agent",
                "tool_calls": [
                    {
                        "tool_call_id": "c1",
                        "function_name": tool,
                        "arguments": {"path": "a.go", "content": "x"},
                    }
                ],
                "observation": {
                    "results": [
                        {
                            "source_call_id": "c1",
                            "content": "ok",
                            "extra": {"is_error": True} if tool_errors else {},
                        }
                    ]
                },
            }
        ],
        "final_metrics": {},
    }


def _make_trial(job: Path, task: str, *, reward=1.0, atif=None, log_text=None, cost=0.5):
    trial = job / f"{task}__abc"
    (trial / "agent").mkdir(parents=True, exist_ok=True)
    _write(
        trial / "result.json",
        {
            "task_name": task,
            "trial_name": trial.name,
            "verifier_result": {"rewards": {"reward": reward}},
            "exception_info": None,
            "agent_result": {"n_input_tokens": 100, "n_output_tokens": 20, "cost_usd": cost},
            "started_at": "2026-12-30T10:00:00Z",
            "finished_at": "2026-12-30T10:00:30Z",
        },
    )
    if atif is not None:
        _write(trial / "agent" / "trajectory.json", atif)
    if log_text is not None:
        _write(trial / "agent" / "forge.log", log_text)
    return trial


class MultiSweL1Tests(unittest.TestCase):
    def test_subset_loads_40_tasks_and_builds_fixed_command(self):
        subset = multi_swe.load_subset()
        self.assertEqual(len(subset["task_names"]), 40)
        self.assertEqual(subset["dataset"], "multi-swe-flash")
        self.assertEqual(len({t["repo"] for t in subset["tasks"]}), 8)

        cmd = multi_swe.build_multi_swe_command(
            model="openai/m",
            task_names=subset["task_names"],
            max_turns=16,
        )
        rendered = multi_swe.common.format_command(cmd)
        self.assertEqual(cmd[cmd.index("--dataset") + 1], "multi-swe-flash")
        self.assertEqual(cmd[cmd.index("--agent") + 1], "eval.harbor.forge_agent:ForgeAgent")
        self.assertEqual(cmd[cmd.index("--ak max_turns") + 1] if "--ak max_turns" in cmd else "16", "16")
        self.assertIn("--ak max_turns=16", rendered)
        names = [cmd[i + 1] for i, token in enumerate(cmd) if token == "--include-task-name"]
        self.assertEqual(names, subset["task_names"])
        self.assertEqual(len(names), 40)
        with self.assertRaises(ValueError):
            multi_swe.select_task_names(subset, ["multi-swe-not-a-task"])
        sliced = multi_swe.select_task_names(subset, subset["task_names"][:14])
        self.assertEqual(len(sliced), 14)

    def test_dry_run_and_list_offline(self):
        buf = io.StringIO()
        with contextlib.redirect_stdout(buf):
            code = multi_swe.main(["--dry-run", "--model", "openai/m"])
        self.assertEqual(code, 0)
        text = buf.getvalue()
        self.assertIn("40 fixed L1 tasks", text)
        self.assertIn("empty_patch_rate < 15.0%", text)
        self.assertIn("--dataset multi-swe-flash", text)
        self.assertEqual(text.count("--include-task-name"), 40)

        buf = io.StringIO()
        with contextlib.redirect_stdout(buf):
            code = multi_swe.main(["--list"])
        self.assertEqual(code, 0)
        self.assertIn("40 tasks", buf.getvalue())

        err = io.StringIO()
        with contextlib.redirect_stderr(err):
            code = multi_swe.main(["--dry-run", "--model", "openai/m", "--tasks", "nope"])
        self.assertEqual(code, 2)

    def test_empty_patch_detection_sources(self):
        with tempfile.TemporaryDirectory() as tmp:
            job = Path(tmp) / "job"
            _make_trial(job, "empty-atig", atif=_atif(False))
            _make_trial(job, "edit-atig", atif=_atif(True))
            _make_trial(job, "log-write", log_text="[tool] read_file\n[tool] write_file\n")
            _make_trial(job, "unknown-source")

            self.assertTrue(multi_swe.detect_empty_patch(job / "empty-atig__abc")["empty"])
            self.assertFalse(multi_swe.detect_empty_patch(job / "edit-atig__abc")["empty"])
            log_result = multi_swe.detect_empty_patch(job / "log-write__abc")
            self.assertFalse(log_result["empty"])
            self.assertEqual(log_result["source"], "log")
            self.assertIsNone(multi_swe.detect_empty_patch(job / "unknown-source__abc")["empty"])

            collected = multi_swe.collect_multi_swe_trials(job)
            self.assertEqual(collected["incomplete"], 0)
            self.assertEqual(len(collected["trials"]), 4)
            summary = multi_swe.compute_empty_patch_summary(collected["trials"])
            self.assertEqual(summary["tasks"], 4)
            self.assertEqual(summary["evaluable_trials"], 3)
            self.assertEqual(summary["unknown_patch_trials"], 1)
            self.assertEqual(summary["empty_patch_trials"], 1)
            self.assertEqual(summary["empty_patch_rate"], 33.3)
            self.assertFalse(summary["empty_patch_target_met"])
            self.assertFalse(summary["full_subset"])

    def test_analyze_dir_cli_and_target_enforcement(self):
        with tempfile.TemporaryDirectory() as tmp:
            job = Path(tmp) / "job"
            job.mkdir()
            # 39 tasks with edit (non-empty) + 1 empty = 1/40 = 2.5% < 15%.
            for i in range(39):
                _make_trial(job, f"multi-swe-a__b-{i}", atif=_atif(True))
            _make_trial(job, "multi-swe-a__b-empty", atif=_atif(False))
            json_out = Path(tmp) / "report.json"
            md_out = Path(tmp) / "report.md"
            buf = io.StringIO()
            with contextlib.redirect_stdout(buf):
                code = multi_swe.main(
                    [
                        "--analyze-dir",
                        str(job),
                        "--json-out",
                        str(json_out),
                        "--md-out",
                        str(md_out),
                        "--require-target",
                    ]
                )
            self.assertEqual(code, 0, buf.getvalue())
            data = json.loads(json_out.read_text(encoding="utf-8"))
            self.assertEqual(data["summary"]["tasks"], 40)
            self.assertEqual(data["summary"]["empty_patch_trials"], 1)
            self.assertEqual(data["summary"]["empty_patch_rate"], 2.5)
            self.assertTrue(data["compliance"]["compliant"])
            self.assertIn("空 patch 率", md_out.read_text(encoding="utf-8"))

            bad_job = Path(tmp) / "badjob"
            bad_job.mkdir()
            for i in range(3):
                _make_trial(
                    bad_job,
                    f"multi-swe-a__b-{i}",
                    atif=_atif(i == 0),  # 2 of 3 empty = 66.7%
                )
            with contextlib.redirect_stdout(io.StringIO()):
                code = multi_swe.main(
                    ["--analyze-dir", str(bad_job), "--require-target"]
                )
            self.assertEqual(code, 1)


class ToolcallSamplingTests(unittest.TestCase):
    def _write_cases(self, path: Path) -> None:
        lines = []
        for cat in ("simple", "multiple", "parallel"):
            for i in range(5):
                lines.append(json.dumps({"id": f"{cat}-{i}", "category": cat}))
        path.write_text("\n".join(lines) + "\n", encoding="utf-8")

    def test_deterministic_stratified_sampling(self):
        with tempfile.TemporaryDirectory() as tmp:
            data = Path(tmp) / "bfcl.jsonl"
            self._write_cases(data)
            cases = sampling.load_cases(data)
            self.assertEqual(len(cases), 15)
            first = sampling.sample_cases(cases, 6, seed=42)
            second = sampling.sample_cases(cases, 6, seed=42)
            other_seed = sampling.sample_cases(cases, 6, seed=7)
            self.assertEqual([c["id"] for c in first], [c["id"] for c in second])
            self.assertNotEqual([c["id"] for c in first], [c["id"] for c in other_seed])
            self.assertEqual(len(first), 6)
            # Stratified round-robin: two per category for 3 categories.
            counts = {}
            for case in first:
                counts[case["category"]] = counts.get(case["category"], 0) + 1
            self.assertEqual(counts, {"parallel": 2, "multiple": 2, "simple": 2})
            filtered = sampling.sample_cases(cases, 4, seed=42, categories=["simple"])
            self.assertTrue(all(c["category"] == "simple" for c in filtered))
            self.assertEqual(len(filtered), 4)
            self.assertEqual(sampling.sample_cases(cases, 100, seed=1).__len__(), 15)
            with self.assertRaises(ValueError):
                sampling.sample_cases(cases, 0)

    def test_sampling_plan_cli_with_and_without_data(self):
        with tempfile.TemporaryDirectory() as tmp:
            data_dir = Path(tmp)
            self._write_cases(data_dir / "bfcl.jsonl")
            _write(data_dir / "itbench.json", {"cases": [
                {"task": f"itbench-{i}", "group": "k8s"} for i in range(8)
            ]})
            plan_out = Path(tmp) / "plan.json"
            buf = io.StringIO()
            with contextlib.redirect_stdout(buf):
                code = sampling.main(
                    [
                        "--dry-run",
                        "--data-dir",
                        str(data_dir),
                        "--sample",
                        "4",
                        "--seed",
                        "9",
                        "--plan-out",
                        str(plan_out),
                        "--require-data",
                    ]
                )
            self.assertEqual(code, 0)
            plan = json.loads(plan_out.read_text(encoding="utf-8"))
            self.assertEqual(plan["benchmarks"]["bfcl"]["status"], "ready")
            self.assertEqual(len(plan["benchmarks"]["bfcl"]["selected_ids"]), 4)
            self.assertEqual(plan["benchmarks"]["itbench"]["status"], "ready")
            self.assertEqual(len(plan["benchmarks"]["itbench"]["selected_ids"]), 4)
            self.assertIn("抽样计划", buf.getvalue())

            # Without data: dry-run succeeds, --require-data fails.
            with contextlib.redirect_stdout(io.StringIO()):
                code = sampling.main(["--dry-run", "--sample", "4"])
            self.assertEqual(code, 0)
            err = io.StringIO()
            with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(err):
                code = sampling.main(["--dry-run", "--sample", "4", "--require-data"])
            self.assertEqual(code, 2)
            self.assertIn("missing data", err.getvalue())

    def test_analysis_baseline_comparison_and_atif_job_dir(self):
        with tempfile.TemporaryDirectory() as tmp:
            results = Path(tmp) / "results.jsonl"
            results.write_text(
                "\n".join(
                    [
                        json.dumps({"id": "bfcl-1", "benchmark": "bfcl", "tool_calls": 10, "tool_errors": 1, "passed": True}),
                        json.dumps({"id": "bfcl-2", "benchmark": "bfcl", "tool_calls": 10, "tool_errors": 1, "passed": False}),
                        json.dumps({"id": "itbench-1", "benchmark": "itbench", "tool_calls": 10, "tool_errors": 2, "passed": True}),
                    ]
                )
                + "\n",
                encoding="utf-8",
            )
            baseline = Path(tmp) / "baseline.json"
            _write(
                baseline,
                {
                    "benchmarks": {
                        "bfcl": {"tool_error_rate": 25.0},
                        "itbench": {"tool_error_rate": 40.0},
                    }
                },
            )
            json_out = Path(tmp) / "analysis.json"
            md_out = Path(tmp) / "analysis.md"
            buf = io.StringIO()
            with contextlib.redirect_stdout(buf):
                code = sampling.main(
                    [
                        "--analyze",
                        str(results),
                        "--baseline",
                        str(baseline),
                        "--json-out",
                        str(json_out),
                        "--md-out",
                        str(md_out),
                        "--require-improvement",
                    ]
                )
            self.assertEqual(code, 0, buf.getvalue())
            data = json.loads(json_out.read_text(encoding="utf-8"))
            self.assertEqual(data["benchmarks"]["bfcl"]["tool_error_rate"], 10.0)
            self.assertEqual(data["benchmarks"]["itbench"]["tool_error_rate"], 20.0)
            self.assertTrue(data["benchmarks"]["bfcl"]["baseline_comparison"]["improved"])
            self.assertTrue(data["benchmarks"]["itbench"]["baseline_comparison"]["improved"])
            self.assertTrue(data["compliance"]["improved"])
            self.assertEqual(data["summary"]["tool_calls"], 30)
            self.assertEqual(data["summary"]["tool_errors"], 4)
            self.assertEqual(data["summary"]["tool_error_rate"], 13.33)
            self.assertIn("工具调用复测报告", md_out.read_text(encoding="utf-8"))

            # A weak improvement (<20% relative) fails --require-improvement.
            weak = Path(tmp) / "weak.json"
            _write(weak, {"benchmarks": {"bfcl": {"tool_error_rate": 11.0}, "itbench": {"tool_error_rate": 21.0}}})
            with contextlib.redirect_stdout(io.StringIO()):
                code = sampling.main(
                    ["--analyze", str(results), "--baseline", str(weak), "--require-improvement"]
                )
            self.assertEqual(code, 1)

    def test_analysis_from_atif_job_dir(self):
        with tempfile.TemporaryDirectory() as tmp:
            job = Path(tmp) / "job"
            _make_trial(job, "bfcl-sample-1", atif=_atif(True, tool_errors=1))
            _make_trial(job, "itbench-sample-1", atif=_atif(True, tool_errors=0))
            records = sampling.load_results(job)
            self.assertEqual(len(records), 2)
            analysis = sampling.compute_analysis(records)
            self.assertEqual(analysis["summary"]["tool_calls"], 2)
            self.assertEqual(analysis["summary"]["tool_errors"], 1)
            self.assertEqual(analysis["benchmarks"]["bfcl"]["tool_error_rate"], 100.0)
            self.assertEqual(analysis["benchmarks"]["itbench"]["tool_error_rate"], 0.0)


if __name__ == "__main__":
    unittest.main()
