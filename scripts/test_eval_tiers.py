import contextlib
import io
import json
import os
import sys
import tempfile
import unittest
from pathlib import Path

SCRIPTS_DIR = Path(__file__).resolve().parent
if str(SCRIPTS_DIR) not in sys.path:
    sys.path.insert(0, str(SCRIPTS_DIR))

import compare_harbor_harnesses as compare  # noqa: E402
import eval_l0_gate as l0  # noqa: E402
import eval_l1_errorset as l1  # noqa: E402
import eval_l2_release as l2  # noqa: E402
import harbor_eval_common as common  # noqa: E402
from eval.harbor import forge_agent  # noqa: E402


class ErrorSetTests(unittest.TestCase):
    def test_load_errorset_27_tasks_grouped(self):
        entries = l1.load_errorset(common.DEFAULT_BASELINE)
        self.assertEqual(len(entries), 27)
        counts = {}
        for entry in entries:
            counts[entry["category"]] = counts.get(entry["category"], 0) + 1
        self.assertEqual(
            counts,
            {
                "max_turns": 11,
                "stream_or_agent_error": 5,
                "verifier_failed": 8,
                "timeout_unscored": 3,
            },
        )
        names = [e["task"] for e in entries]
        self.assertEqual(len(set(names)), 27)
        self.assertIn("caffe-cifar-10", names)
        self.assertIn("regex-chess", names)
        self.assertIn("nginx-request-logging", names)
        for entry in entries:
            self.assertTrue(entry["task"])
            self.assertTrue(entry["label"])
        unscored = [e for e in entries if e["category"] == "timeout_unscored"]
        self.assertTrue(all(e["baseline_group"] == "unscored_timeout_errors" for e in unscored))

    def test_select_tasks_round_robin_and_filters(self):
        entries = l1.load_errorset(common.DEFAULT_BASELINE)
        self.assertEqual(len(l1.select_tasks(entries)), 27)

        picked = [e["task"] for e in l1.select_tasks(entries, limit=6)]
        self.assertEqual(len(picked), 6)
        categories = {e["category"] for e in l1.select_tasks(entries, limit=6)}
        self.assertEqual(
            categories,
            {"max_turns", "stream_or_agent_error", "verifier_failed", "timeout_unscored"},
        )
        # deterministic + preserves baseline order
        again = [e["task"] for e in l1.select_tasks(entries, limit=6)]
        self.assertEqual(picked, again)
        order = {e["task"]: i for i, e in enumerate(entries)}
        self.assertEqual(picked, sorted(picked, key=lambda t: order[t]))

        only_verifier = l1.select_tasks(entries, categories=["verifier_failed"])
        self.assertEqual(len(only_verifier), 8)
        self.assertTrue(all(e["category"] == "verifier_failed" for e in only_verifier))

        explicit = l1.select_tasks(entries, tasks=["mailman", "caffe-cifar-10"])
        self.assertEqual([e["task"] for e in explicit], ["mailman", "caffe-cifar-10"])

        with self.assertRaises(ValueError):
            l1.select_tasks(entries, tasks=["not-a-task"])
        with self.assertRaises(ValueError):
            l1.select_tasks(entries, limit=0)

    def test_l1_cli_list_and_dry_run(self):
        buf = io.StringIO()
        with contextlib.redirect_stdout(buf):
            code = l1.main(["--list", "--select", "4"])
        self.assertEqual(code, 0)
        out = buf.getvalue()
        self.assertIn("| 1 |", out)
        self.assertIn("`caffe-cifar-10`", out)

        with tempfile.TemporaryDirectory() as tmp:
            manifest = Path(tmp) / "manifest.json"
            buf = io.StringIO()
            with contextlib.redirect_stdout(buf):
                code = l1.main(
                    [
                        "--dry-run",
                        "--model",
                        "openai/test-model",
                        "--select",
                        "5",
                        "--agent-timeout-multiplier",
                        "1.5",
                        "--timeout-multiplier",
                        "2.0",
                        "--manifest-out",
                        str(manifest),
                    ]
                )
            self.assertEqual(code, 0)
            text = buf.getvalue()
            self.assertIn("--include-task-name", text)
            self.assertIn("--ak max_turns=128", text)
            self.assertIn("--ak tool_profile=headless", text)
            self.assertIn("--ak sandbox=false", text)
            self.assertIn("--agent-timeout-multiplier 1.5", text)
            self.assertIn("--timeout-multiplier 2", text)
            data = json.loads(manifest.read_text(encoding="utf-8"))
            self.assertEqual(data["tier"], "L1")
            self.assertEqual(data["count"], 5)
            self.assertEqual(len(data["tasks"]), 5)
            self.assertIn("eval.harbor.forge_agent:ForgeAgent", data["command"])

    def test_l1_requires_model_for_real_run(self):
        err = io.StringIO()
        with contextlib.redirect_stderr(err):
            code = l1.main(["--select", "1"])
        self.assertEqual(code, 2)
        self.assertIn("--model", err.getvalue())

    def test_build_l1_command_contains_all_tasks_in_order(self):
        entries = l1.load_errorset(common.DEFAULT_BASELINE)[:3]
        cmd = l1.build_l1_command(model="openai/m", entries=entries, max_turns=128)
        names = [cmd[i + 1] for i, token in enumerate(cmd) if token == "--include-task-name"]
        self.assertEqual(names, [e["task"] for e in entries])
        self.assertIn("--agent", cmd)
        self.assertEqual(cmd[cmd.index("--agent") + 1], "eval.harbor.forge_agent:ForgeAgent")


class L2Tests(unittest.TestCase):
    def test_expected_task_count(self):
        self.assertEqual(l2.expected_task_count(), 89)

    def test_l2_dry_run_command(self):
        buf = io.StringIO()
        with contextlib.redirect_stdout(buf):
            code = l2.main(["--dry-run", "--model", "openai/m", "--tag", "v1.1.0"])
        self.assertEqual(code, 0)
        text = buf.getvalue()
        self.assertIn("terminal-bench@2.0", text)
        self.assertIn("89 tasks", text)
        self.assertIn("--ak max_turns=128", text)
        self.assertIn("--timeout-multiplier 1", text)
        self.assertIn("--agent-timeout-multiplier 1", text)
        self.assertIn("--job-name release-v1.1.0", text)
        self.assertIn("Compliance: Pass@1>=75.0%", text)
        self.assertIn("terminal-bench-2.0-v1.1.0.json", text)
        self.assertNotIn("--include-task-name", text)

    def test_l2_requires_model(self):
        err = io.StringIO()
        with contextlib.redirect_stderr(err):
            code = l2.main([])
        self.assertEqual(code, 2)

    @staticmethod
    def _atif(synthetic: bool = False, tool_errors: int = 0) -> dict:
        call_id = "forge-log-1" if synthetic else "call-1"
        results = [
            {
                "source_call_id": call_id,
                "content": "ok",
                "extra": {"is_error": True} if tool_errors else {},
            }
        ]
        return {
            "schema_version": "ATIF-v1.5",
            "session_id": "s",
            "agent": {"name": "forge", "version": "1.3.0"},
            "steps": [
                {
                    "source": "user",
                    "message": "fix it",
                },
                {
                    "source": "agent",
                    "message": "",
                    "tool_calls": [
                        {
                            "tool_call_id": call_id,
                            "function_name": "read_file",
                            "arguments": {"path": "a.go"},
                        }
                    ],
                    "observation": {"results": results},
                },
            ],
            "final_metrics": {"total_prompt_tokens": 10},
        }

    @staticmethod
    def _write_trial(
        job: Path,
        idx: int,
        *,
        reward: float | None = 1.0,
        exception: str | None = None,
        atif: dict | None = None,
        cost: float = 0.1,
    ) -> Path:
        trial = job / f"task-{idx:03d}__abc"
        (trial / "agent").mkdir(parents=True, exist_ok=True)
        result = {
            "task_name": f"task-{idx:03d}",
            "trial_name": trial.name,
            "verifier_result": {"rewards": {"reward": reward}} if reward is not None else None,
            "exception_info": (
                {"exception_type": exception, "exception_message": "boom"} if exception else None
            ),
            "agent_result": {
                "n_input_tokens": 100,
                "n_output_tokens": 20,
                "n_cache_tokens": 5,
                "cost_usd": cost,
            },
            "started_at": "2026-12-30T10:00:00Z",
            "finished_at": "2026-12-30T10:00:30Z",
        }
        (trial / "result.json").write_text(json.dumps(result), encoding="utf-8")
        if atif is not None:
            (trial / "agent" / "trajectory.json").write_text(
                json.dumps(atif), encoding="utf-8"
            )
        return trial

    def test_validate_atif_true_trajectory(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            valid = root / "valid.json"
            valid.write_text(json.dumps(self._atif()), encoding="utf-8")
            result = l2.validate_atif_trajectory(valid)
            self.assertTrue(result["valid"], result["errors"])
            self.assertEqual(result["tool_calls"], 1)
            self.assertEqual(result["synthetic_calls"], 0)

            synthetic = root / "synthetic.json"
            synthetic.write_text(json.dumps(self._atif(synthetic=True)), encoding="utf-8")
            result = l2.validate_atif_trajectory(synthetic)
            self.assertFalse(result["valid"])
            self.assertEqual(result["synthetic_calls"], 1)
            self.assertTrue(any("forge-log" in e for e in result["errors"]))

            missing = l2.validate_atif_trajectory(root / "missing.json")
            self.assertFalse(missing["valid"])
            self.assertIn("trajectory.json missing", missing["errors"])

            bad = root / "bad.json"
            bad.write_text(
                json.dumps(
                    {
                        "schema_version": "ATIF-v1.5",
                        "steps": [{"tool_calls": [{"function_name": "read_file", "arguments": "x"}]}],
                    }
                ),
                encoding="utf-8",
            )
            result = l2.validate_atif_trajectory(bad)
            self.assertFalse(result["valid"])
            self.assertTrue(any("tool_call_id" in e for e in result["errors"]))
            self.assertTrue(any("arguments" in e for e in result["errors"]))
            self.assertTrue(any("final_metrics" in e for e in result["errors"]))

            empty = root / "empty.json"
            empty.write_text(
                json.dumps(
                    {
                        "schema_version": "ATIF-v1.5",
                        "steps": [{"source": "user", "message": "hi"}],
                        "final_metrics": {"total_prompt_tokens": 1},
                    }
                ),
                encoding="utf-8",
            )
            result = l2.validate_atif_trajectory(empty)
            self.assertFalse(result["valid"])
            self.assertTrue(any("no tool_calls" in e for e in result["errors"]))

    def test_l2_compliance_pass_and_fail_thresholds(self):
        passing = {
            "tasks": 89,
            "passed": 67,
            "overall_pass_rate": 75.3,
            "agent_timeout_errors": 4,
            "agent_timeout_rate": 4.5,
            "cost_usd": 9.8,
            "atif_valid": 89,
            "atif_valid_rate": 100.0,
            "incomplete_trials": 0,
        }
        result = l2.evaluate_l2_compliance(passing)
        self.assertTrue(result["compliant"], result)
        self.assertEqual({c["id"] for c in result["checks"]}, {
            "pass_at_1", "agent_timeout_rate", "cost_budget", "true_atif", "full_tasks"
        })

        failing = dict(passing, passed=62, overall_pass_rate=69.7)
        failing["agent_timeout_rate"] = 5.0
        failing["cost_usd"] = 11.0
        failing["atif_valid_rate"] = 98.9
        failing["atif_valid"] = 88
        result = l2.evaluate_l2_compliance(failing)
        self.assertFalse(result["compliant"])
        failed_ids = {c["id"] for c in result["checks"] if not c["passed"]}
        self.assertEqual(
            failed_ids, {"pass_at_1", "agent_timeout_rate", "cost_budget", "true_atif"}
        )

        partial = dict(passing, tasks=34, passed=26, overall_pass_rate=76.5, atif_valid=34)
        result = l2.evaluate_l2_compliance(partial)
        self.assertFalse(result["compliant"])
        self.assertIn("full_tasks", {c["id"] for c in result["checks"] if not c["passed"]})

    def test_l2_analyze_job_dir_generates_baseline_and_compliance(self):
        with tempfile.TemporaryDirectory() as tmp:
            job = Path(tmp) / "job"
            job.mkdir()
            for idx in range(89):
                passed = idx < 67
                exception = "AgentTimeoutError" if idx in (85, 86, 87, 88) else None
                self._write_trial(
                    job,
                    idx,
                    reward=1.0 if passed else (None if exception else 0.0),
                    exception=exception,
                    atif=self._atif(),
                    cost=0.1,
                )
            # Incomplete trial directory must be counted but not in denominator.
            (job / "crashed__def" / "agent").mkdir(parents=True)
            (job / "crashed__def" / "exception.txt").write_text("x\n", encoding="utf-8")

            json_out = Path(tmp) / "base.json"
            md_out = Path(tmp) / "base.md"
            buf = io.StringIO()
            with contextlib.redirect_stdout(buf):
                code = l2.main(
                    [
                        "--analyze-dir",
                        str(job),
                        "--tag",
                        "v1.3.0",
                        "--baseline-json-out",
                        str(json_out),
                        "--baseline-md-out",
                        str(md_out),
                        "--require-compliance",
                    ]
                )
            self.assertEqual(code, 0, buf.getvalue())
            data = json.loads(json_out.read_text(encoding="utf-8"))
            self.assertEqual(data["status"], "measured")
            self.assertEqual(data["summary"]["tasks"], 89)
            self.assertEqual(data["summary"]["passed"], 67)
            self.assertEqual(data["summary"]["overall_pass_rate"], 75.3)
            self.assertEqual(data["summary"]["agent_timeout_errors"], 4)
            self.assertEqual(data["summary"]["agent_timeout_rate"], 4.5)
            self.assertEqual(data["summary"]["atif_valid_rate"], 100.0)
            self.assertEqual(data["summary"]["incomplete_trials"], 1)
            self.assertAlmostEqual(data["summary"]["cost_usd"], 8.9)
            self.assertTrue(data["compliance"]["compliant"])
            md = md_out.read_text(encoding="utf-8")
            self.assertIn("合规验收", md)
            self.assertIn("75.3%", md)
            self.assertIn("4.5%", md)
            self.assertIn("100.0%", md)

    def test_l2_analyze_dir_fails_compliance_without_true_atif(self):
        with tempfile.TemporaryDirectory() as tmp:
            job = Path(tmp) / "job"
            job.mkdir()
            for idx in range(2):
                self._write_trial(
                    job,
                    idx,
                    reward=1.0,
                    atif=self._atif(synthetic=idx == 1),
                    cost=0.1,
                )
            json_out = Path(tmp) / "base.json"
            md_out = Path(tmp) / "base.md"
            with contextlib.redirect_stdout(io.StringIO()):
                code = l2.main(
                    [
                        "--analyze-dir",
                        str(job),
                        "--tag",
                        "v1.3.0",
                        "--baseline-json-out",
                        str(json_out),
                        "--baseline-md-out",
                        str(md_out),
                        "--require-compliance",
                    ]
                )
            self.assertEqual(code, 1)
            data = json.loads(json_out.read_text(encoding="utf-8"))
            checks = {c["id"]: c for c in data["compliance"]["checks"]}
            self.assertFalse(checks["true_atif"]["passed"])
            self.assertFalse(checks["full_tasks"]["passed"])
            self.assertFalse(data["compliance"]["compliant"])
            self.assertIn("ATIF", md_out.read_text(encoding="utf-8"))

    def test_l2_dry_run_emits_offline_template(self):
        with tempfile.TemporaryDirectory() as tmp:
            json_out = Path(tmp) / "tb2-v1.3.0.json"
            md_out = Path(tmp) / "tb2-v1.3.0.md"
            buf = io.StringIO()
            with contextlib.redirect_stdout(buf):
                code = l2.main(
                    [
                        "--dry-run",
                        "--emit-template",
                        "--model",
                        "openai/m",
                        "--baseline-json-out",
                        str(json_out),
                        "--baseline-md-out",
                        str(md_out),
                    ]
                )
            self.assertEqual(code, 0)
            data = json.loads(json_out.read_text(encoding="utf-8"))
            self.assertEqual(data["status"], "template")
            self.assertEqual(data["summary"]["tasks"], 0)
            self.assertTrue(data["compliance"]["pending"])
            self.assertFalse(data["compliance"]["compliant"])
            self.assertTrue(all(c["pending"] for c in data["compliance"]["checks"]))
            md = md_out.read_text(encoding="utf-8")
            self.assertIn("模板 / 待实测", md)
            self.assertNotIn("75.3%", md)
            self.assertIn("Compliance: Pass@1>=75.0%", buf.getvalue())


class L0GateTests(unittest.TestCase):
    def _report(self, **overrides):
        results = [
            {"id": f"realworld-{i}", "passed": i < 11, "toolCalls": 1} for i in range(21)
        ]
        report = {
            "suiteName": "realworld",
            "total": 21,
            "passed": 11,
            "toolErrorRate": 0,
            "truncationRate": 0,
            "results": results,
        }
        report.update(overrides)
        return report

    def test_verify_scripted_report_accepts_expected_baseline(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "report.json"
            path.write_text(json.dumps(self._report()), encoding="utf-8")
            self.assertEqual(l0.verify_scripted_report(path), [])

    def test_verify_scripted_report_rejects_regressions(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "report.json"
            path.write_text(json.dumps(self._report(passed=10)), encoding="utf-8")
            errors = l0.verify_scripted_report(path)
            self.assertTrue(any("passed=10" in e for e in errors))

            path.write_text(json.dumps(self._report(truncationRate=5.0)), encoding="utf-8")
            errors = l0.verify_scripted_report(path)
            self.assertTrue(any("truncationRate" in e for e in errors))

            path.write_text(json.dumps(self._report(total=17)), encoding="utf-8")
            errors = l0.verify_scripted_report(path)
            self.assertTrue(any("total=17" in e for e in errors))

    def test_verify_scripted_report_missing_file(self):
        with tempfile.TemporaryDirectory() as tmp:
            errors = l0.verify_scripted_report(Path(tmp) / "missing.json")
            self.assertEqual(len(errors), 1)
            self.assertIn("missing", errors[0])

    def test_default_mode_is_fast_and_full_flag_runs_full_go_test(self):
        parser = l0.build_parser()
        default_args = parser.parse_args([])
        self.assertFalse(default_args.full)
        steps = l0.build_steps(default_args)
        go_steps = [s for s in steps if s["name"].startswith("go:")]
        self.assertEqual(len(go_steps), 1)
        cmd = go_steps[0]["cmd"]
        self.assertIn("-run", cmd)
        self.assertIn(
            "TestRealworldRegressionSuite|TestRealworldSuiteScriptedBaseline",
            cmd[cmd.index("-run") + 1],
        )
        names = {s["name"] for s in steps}
        for expected in (
            "python: harness comparison tests",
            "python: osworld lite tests",
            "python: p3.2 offline verify tests",
            "python: p3.3 offline verify tests",
        ):
            self.assertIn(expected, names)

        full_args = parser.parse_args(["--full"])
        self.assertTrue(full_args.full)
        full_go = [s for s in l0.build_steps(full_args) if s["name"].startswith("go:")][0]
        self.assertNotIn("-run", full_go["cmd"])

        # --fast remains accepted as a backwards-compatible alias for the default.
        fast_args = parser.parse_args(["--fast"])
        fast_go = [s for s in l0.build_steps(fast_args) if s["name"].startswith("go:")][0]
        self.assertIn("-run", fast_go["cmd"])

        with contextlib.redirect_stderr(io.StringIO()):
            with self.assertRaises(SystemExit):
                parser.parse_args(["--fast", "--full"])


class HarborCommonTests(unittest.TestCase):
    def test_latest_job_dir_resolves_relative_against_base(self):
        from datetime import datetime, timezone

        with tempfile.TemporaryDirectory() as tmp:
            base = Path(tmp) / "repo"
            jobs = base / "jobs"
            older = jobs / "2026-12-15__10-00-00"
            newer = jobs / "2026-12-16__10-00-00"
            for job in (older, newer):
                job.mkdir(parents=True)
                (job / "result.json").write_text("{}", encoding="utf-8")
            import os

            os.utime(older / "result.json", (1000, 1000))
            os.utime(newer / "result.json", (2000, 2000))
            found = common.latest_job_dir(Path("jobs"), base=base)
            self.assertEqual(found, newer.resolve())
            self.assertIsNone(common.latest_job_dir(Path("missing"), base=base))
            self.assertIsNone(
                common.latest_job_dir(
                    Path("jobs"), since=datetime.now(timezone.utc).timestamp() + 60, base=base
                )
            )


class HarnessComparisonTests(unittest.TestCase):
    def test_default_config_is_valid(self):
        cfg = compare.load_config(compare.DEFAULT_CONFIG)
        ids = [h["id"] for h in cfg["harnesses"]]
        self.assertEqual(ids, ["forge", "terminus-2", "opencode", "claude-code", "codex"])
        self.assertEqual(cfg["dataset"], "harbor-index")
        self.assertTrue(cfg["model"])

    def test_build_plan_same_model_and_tasks(self):
        cfg = compare.load_config(compare.DEFAULT_CONFIG)
        plan = compare.build_plan(cfg, model="openai/same-model", n_tasks_override=8)
        self.assertEqual(len(plan["harnesses"]), 5)
        for entry in plan["harnesses"]:
            cmd = entry["command"]
            self.assertEqual(cmd[cmd.index("--model") + 1], "openai/same-model")
            self.assertEqual(cmd[cmd.index("--dataset") + 1], "harbor-index")
            self.assertEqual(cmd[cmd.index("--n-tasks") + 1], "8")
        forge = plan["harnesses"][0]
        self.assertIn("max_turns=128", forge["command"])
        self.assertEqual(
            forge["command"][forge["command"].index("--agent") + 1],
            "eval.harbor.forge_agent:ForgeAgent",
        )
        terminus = plan["harnesses"][1]
        self.assertEqual(terminus["command"][terminus["command"].index("--agent") + 1], "terminus-2")
        self.assertNotIn("--ak", terminus["command"])
        dirs = [h["jobs_dir"] for h in plan["harnesses"]]
        self.assertEqual(len(set(dirs)), 5)

        pinned = compare.build_plan(cfg, tasks_override=["task-a", "task-b"])
        for entry in pinned["harnesses"]:
            cmd = entry["command"]
            self.assertNotIn("--n-tasks", cmd)
            names = [cmd[i + 1] for i, token in enumerate(cmd) if token == "--include-task-name"]
            self.assertEqual(names, ["task-a", "task-b"])

    def test_compare_dry_run(self):
        buf = io.StringIO()
        with contextlib.redirect_stdout(buf):
            code = compare.main(
                ["--dry-run", "--model", "openai/same-model", "--tasks", "task-a,task-b"]
            )
        self.assertEqual(code, 0)
        text = buf.getvalue()
        for agent in ("eval.harbor.forge_agent:ForgeAgent", "terminus-2", "opencode", "claude-code", "codex"):
            self.assertIn(agent, text)
        self.assertIn("--include-task-name task-a", text)

    def test_aggregate_root_computes_metrics(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "harness-compare"

            def add_trial(harness, job, task, reward, in_tok, out_tok, cost, seconds, exception=None):
                from datetime import datetime, timedelta

                trial = root / harness / job / f"{task}__abc"
                (trial / "agent").mkdir(parents=True)
                start = datetime(2026, 12, 16, 0, 0, 0)
                result = {
                    "task_name": task,
                    "trial_name": f"{task}__abc",
                    "verifier_result": {"rewards": {"reward": reward}},
                    "agent_result": {
                        "n_input_tokens": in_tok,
                        "n_output_tokens": out_tok,
                        "n_cache_tokens": 0,
                        "cost_usd": cost,
                    },
                    "started_at": start.isoformat() + "Z",
                    "finished_at": (start + timedelta(seconds=seconds)).isoformat() + "Z",
                    "exception_info": {"exception_type": exception} if exception else None,
                }
                (trial / "result.json").write_text(json.dumps(result), encoding="utf-8")
                (trial / "agent" / "trajectory.json").write_text(
                    json.dumps({"steps": [{"tool_calls": [{"tool_call_id": "1"}]}]}),
                    encoding="utf-8",
                )

            add_trial("forge", "2026-12-16__01-00-00", "task-a", 1.0, 100, 10, 0.5, 30)
            add_trial("forge", "2026-12-16__01-00-00", "task-b", 0.0, 200, 20, 1.0, 60, "AgentTimeoutError")
            add_trial("terminus-2", "2026-12-16__01-00-00", "task-a", 0.0, 500, 50, 2.0, 120)

            result = compare.aggregate_root(root, harness_specs=[{"id": "forge", "label": "Forge"}])
            by_id = {h["id"]: h for h in result["harnesses"]}
            forge = by_id["forge"]
            self.assertEqual(forge["label"], "Forge")
            self.assertEqual(forge["n_trials"], 2)
            self.assertEqual(forge["passed"], 1)
            self.assertEqual(forge["pass_at_1"], 50.0)
            self.assertEqual(forge["input_tokens"], 300)
            self.assertEqual(forge["output_tokens"], 30)
            self.assertAlmostEqual(forge["cost_usd"], 1.5)
            self.assertEqual(forge["duration_sec"], 90.0)
            self.assertEqual(forge["errors"], 1)
            self.assertEqual(forge["tool_calls"], 2)
            self.assertEqual(by_id["terminus-2"]["pass_at_1"], 0.0)

            md = compare.render_markdown(result)
            self.assertIn("| Forge | 2 | 1 | 50.0%", md)
            self.assertIn("terminus-2", md)

            json_out = Path(tmp) / "cmp.json"
            md_out = Path(tmp) / "cmp.md"
            with contextlib.redirect_stdout(io.StringIO()):
                code = compare.main(
                    ["--aggregate", str(root), "--json-out", str(json_out), "--md-out", str(md_out)]
                )
            self.assertEqual(code, 0)
            data = json.loads(json_out.read_text(encoding="utf-8"))
            self.assertEqual(len(data["harnesses"]), 2)
            self.assertIn("Pass@1", md_out.read_text(encoding="utf-8"))

    def test_aggregate_empty_root_and_skips_incomplete_trials(self):
        with tempfile.TemporaryDirectory() as tmp:
            empty_root = Path(tmp) / "empty"
            empty_root.mkdir()
            empty = compare.aggregate_root(empty_root)
            self.assertEqual(empty["harnesses"], [])
            md = compare.render_markdown(empty)
            self.assertIn("无结果", md)

            root = Path(tmp) / "harness-compare"
            job = root / "forge" / "2026-12-16__01-00-00"
            complete = job / "task-a__abc"
            complete.mkdir(parents=True)
            (complete / "result.json").write_text(
                json.dumps(
                    {
                        "task_name": "task-a",
                        "verifier_result": {"rewards": {"reward": 1.0}},
                        "agent_result": {"n_input_tokens": 10, "n_output_tokens": 2, "cost_usd": 0.1},
                    }
                ),
                encoding="utf-8",
            )
            phantom = job / "task-b__def"
            (phantom / "agent").mkdir(parents=True)
            (phantom / "exception.txt").write_text(
                "Traceback (most recent call last):\nRuntimeError: boom\n", encoding="utf-8"
            )
            result = compare.aggregate_root(root)
            forge = result["harnesses"][0]
            self.assertEqual(forge["n_trials"], 1)
            self.assertEqual(forge["passed"], 1)
            self.assertEqual(forge["pass_at_1"], 100.0)
            self.assertEqual(forge["input_tokens"], 10)


class ForgeBinaryGateTests(unittest.TestCase):
    def _fake_binary(self, tmp: str, name: str = "fake-forge-linux") -> Path:
        path = Path(tmp) / name
        path.write_bytes(b"fake-binary")
        return path

    def test_validate_forge_binary_identity_accepts_matching_commit(self):
        with tempfile.TemporaryDirectory() as tmp:
            binary = self._fake_binary(tmp)
            revision = "a" * 40
            identity = forge_agent.validate_forge_binary_identity(
                binary,
                expected_version="v1.1.0",
                expected_commit=revision[:12],
                build_info_reader=lambda _path: {
                    "vcs.revision": revision,
                    "vcs.modified": "false",
                    "GOOS": "linux",
                    "GOARCH": "amd64",
                },
            )
            self.assertEqual(identity["revision_short"], revision[:12])
            self.assertFalse(identity["modified"])
            self.assertEqual(identity["goos"], "linux")
            self.assertEqual(identity["expected_version"], "v1.1.0")

    def test_validate_forge_binary_identity_rejects_stale_dirty_and_missing(self):
        with tempfile.TemporaryDirectory() as tmp:
            binary = self._fake_binary(tmp)
            revision = "b" * 40
            with self.assertRaises(forge_agent.ForgeBinaryValidationError) as ctx:
                forge_agent.validate_forge_binary_identity(
                    binary,
                    expected_commit="c" * 40,
                    build_info_reader=lambda _path: {
                        "vcs.revision": revision,
                        "vcs.modified": "false",
                    },
                )
            self.assertIn("was built from commit", str(ctx.exception))

            with self.assertRaises(forge_agent.ForgeBinaryValidationError) as ctx:
                forge_agent.validate_forge_binary_identity(
                    binary,
                    expected_commit=revision,
                    build_info_reader=lambda _path: {
                        "vcs.revision": revision,
                        "vcs.modified": "true",
                    },
                )
            self.assertIn("dirty worktree", str(ctx.exception))

            allowed = forge_agent.validate_forge_binary_identity(
                binary,
                expected_commit=revision,
                allow_dirty=True,
                build_info_reader=lambda _path: {
                    "vcs.revision": revision,
                    "vcs.modified": "true",
                },
            )
            self.assertTrue(allowed["modified"])

            with self.assertRaises(forge_agent.ForgeBinaryValidationError):
                forge_agent.validate_forge_binary_identity(
                    binary,
                    expected_commit=revision,
                    build_info_reader=lambda _path: {"vcs.modified": "false"},
                )
            with self.assertRaises(forge_agent.ForgeBinaryValidationError):
                forge_agent.validate_forge_binary_identity(
                    Path(tmp) / "missing-binary",
                    expected_commit=revision,
                )

    def test_parse_go_build_info_and_strict_version_output(self):
        output = (
            "bin/forge-linux-amd64: go1.27.4\n"
            "\tpath\tgithub.com/Mirelth/Mirelth-Forge/cmd/forge\n"
            "\tbuild\tGOOS=linux\n"
            "\tbuild\tvcs.revision=abc123\n"
            "\tbuild\tvcs.modified=false\n"
        )
        settings = forge_agent.parse_go_build_info(output)
        self.assertEqual(settings["vcs.revision"], "abc123")
        self.assertEqual(settings["GOOS"], "linux")

        self.assertEqual(
            forge_agent.validate_forge_version_output(
                "forge 1.1.0 (Powered by synth)\n", expected_version="v1.1.0"
            ),
            "1.1.0",
        )
        self.assertEqual(
            forge_agent.validate_forge_version_output(
                "forge v1.1.2-dev.1 (Powered by synth)\n"
            ),
            "v1.1.2-dev.1",
        )
        with self.assertRaises(forge_agent.ForgeBinaryValidationError):
            forge_agent.validate_forge_version_output(
                "forge 1.0.0 (Powered by synth)\n", expected_version="1.1.0"
            )
        with self.assertRaises(forge_agent.ForgeBinaryValidationError):
            forge_agent.validate_forge_version_output("dev build\n")

    def test_entry_gate_resolves_head_and_runs_version_when_injected(self):
        head = common.git_head_commit()
        self.assertIsNotNone(head)
        with tempfile.TemporaryDirectory() as tmp:
            binary = Path(tmp) / "forge.exe"
            binary.write_bytes(b"fake")

            class _Proc:
                returncode = 0
                stdout = "forge 1.1.0 (Powered by synth)\n"
                stderr = ""

            identity = common.validate_forge_entry_gate(
                binary,
                expected_version="1.1.0",
                expected_commit="HEAD",
                build_info_reader=lambda _path: {
                    "vcs.revision": head,
                    "vcs.modified": "false",
                },
                version_runner=lambda cmd, **kwargs: _Proc(),
            )
            self.assertEqual(identity["repo_commit"], head)
            self.assertEqual(identity["version"], "1.1.0")
            self.assertIn("commit=", common.format_forge_identity(identity))

            with self.assertRaises(common.ForgeBinaryValidationError):
                common.validate_forge_entry_gate(
                    binary,
                    expected_version="2.0.0",
                    expected_commit="HEAD",
                    build_info_reader=lambda _path: {
                        "vcs.revision": head,
                        "vcs.modified": "false",
                    },
                    version_runner=lambda cmd, **kwargs: _Proc(),
                )

    def test_gate_rejects_stale_binary_at_l1_and_l2_entry_before_harbor(self):
        with tempfile.TemporaryDirectory() as tmp:
            binary = self._fake_binary(tmp)
            head = common.git_head_commit()
            stale = lambda _path: {  # noqa: E731
                "vcs.revision": "f" * 40,
                "vcs.modified": "false",
            }
            with self.assertRaises(common.ForgeBinaryValidationError):
                common.validate_forge_entry_gate(
                    binary,
                    expected_commit=head,
                    build_info_reader=stale,
                )
            err = io.StringIO()
            with contextlib.redirect_stderr(err):
                code = l1.main(
                    ["--model", "openai/m", "--forge-bin", str(Path(tmp) / "missing")]
                )
            self.assertEqual(code, 2)
            self.assertIn("gate failed", err.getvalue())
            err = io.StringIO()
            with contextlib.redirect_stderr(err):
                code = l2.main(
                    ["--model", "openai/m", "--forge-bin", str(Path(tmp) / "missing")]
                )
            self.assertEqual(code, 2)
            self.assertIn("gate failed", err.getvalue())

    def test_l1_l2_pass_tool_profile_verify_and_timeout_fallback(self):
        entries = l1.load_errorset(common.DEFAULT_BASELINE)[:1]
        cmd = l1.build_l1_command(
            model="openai/m",
            entries=entries,
            tool_profile="coding",
            verify="always",
            agent_timeout_sec=900,
        )
        rendered = common.format_command(cmd)
        self.assertIn("--ak tool_profile=coding", rendered)
        self.assertIn("--ak verify=always", rendered)
        self.assertIn("--ak agent_timeout_sec=900", rendered)
        l2_cmd = l2.build_l2_command(
            model="openai/m",
            tool_profile="desktop",
            verify="off",
            agent_timeout_sec=1200,
        )
        l2_rendered = common.format_command(l2_cmd)
        self.assertIn("--ak tool_profile=desktop", l2_rendered)
        self.assertIn("--ak verify=off", l2_rendered)
        self.assertIn("--ak agent_timeout_sec=1200", l2_rendered)

        buf = io.StringIO()
        with contextlib.redirect_stdout(buf):
            code = l1.main(
                [
                    "--dry-run",
                    "--model",
                    "openai/m",
                    "--select",
                    "1",
                    "--tool-profile",
                    "full",
                    "--verify",
                    "auto",
                    "--agent-timeout-sec",
                    "600",
                ]
            )
        self.assertEqual(code, 0)
        out = buf.getvalue()
        self.assertIn("--ak tool_profile=full", out)
        self.assertIn("--ak verify=auto", out)
        self.assertIn("--ak agent_timeout_sec=600", out)

    def test_l1_and_l2_commands_pass_gate_kwargs_to_forge_agent(self):
        entries = l1.load_errorset(common.DEFAULT_BASELINE)[:1]
        cmd = l1.build_l1_command(
            model="openai/m",
            entries=entries,
            binary_path="bin/custom-forge",
            expected_version="1.1.0",
            expected_commit="abc1234",
            allow_dirty_binary=True,
        )
        rendered = common.format_command(cmd)
        self.assertIn("--ak binary_path=bin/custom-forge", rendered)
        self.assertIn("--ak expected_version=1.1.0", rendered)
        self.assertIn("--ak expected_commit=abc1234", rendered)
        self.assertIn("--ak allow_dirty_binary=true", rendered)
        l2_cmd = l2.build_l2_command(
            model="openai/m",
            expected_version="1.1.0",
            expected_commit="abc1234",
        )
        l2_rendered = common.format_command(l2_cmd)
        self.assertIn("--ak expected_version=1.1.0", l2_rendered)
        self.assertIn("--ak expected_commit=abc1234", l2_rendered)

        buf = io.StringIO()
        with contextlib.redirect_stdout(buf):
            l1.main(["--dry-run", "--model", "openai/m", "--select", "2"])
        self.assertIn("Forge gate:", buf.getvalue())

    def test_allow_dirty_env_default_and_cli_precedence(self):
        from unittest import mock

        self.assertFalse(common.resolve_allow_dirty_binary(None, {}))
        self.assertTrue(
            common.resolve_allow_dirty_binary(
                None, {"FORGE_ALLOW_DIRTY_BINARY": "1"}
            )
        )
        self.assertTrue(
            common.resolve_allow_dirty_binary(
                None, {"FORGE_ALLOW_DIRTY_BINARY": "true"}
            )
        )
        self.assertFalse(
            common.resolve_allow_dirty_binary(
                False, {"FORGE_ALLOW_DIRTY_BINARY": "1"}
            )
        )
        self.assertTrue(common.resolve_allow_dirty_binary(True, {}))

        parser = l1.build_parser()
        self.assertIsNone(parser.parse_args(["--list"]).allow_dirty_binary)
        self.assertTrue(
            parser.parse_args(["--list", "--allow-dirty-binary"]).allow_dirty_binary
        )
        self.assertFalse(
            parser.parse_args(["--list", "--no-allow-dirty-binary"]).allow_dirty_binary
        )
        l2_parser = l2.build_parser()
        self.assertFalse(
            l2_parser.parse_args(["--dry-run", "--no-allow-dirty-binary"]).allow_dirty_binary
        )

        captured: dict[str, object] = {}

        def fake_gate(*_args, **kwargs):
            captured.update(kwargs)
            raise common.ForgeBinaryValidationError("captured")

        with mock.patch.object(
            l1.common, "validate_forge_entry_gate", side_effect=fake_gate
        ), mock.patch.dict(os.environ, {"FORGE_ALLOW_DIRTY_BINARY": "1"}):
            with contextlib.redirect_stderr(io.StringIO()):
                code = l1.main(["--model", "openai/m"])
            self.assertEqual(code, 2)
            self.assertTrue(captured["allow_dirty"])

        captured.clear()
        with mock.patch.object(
            l1.common, "validate_forge_entry_gate", side_effect=fake_gate
        ), mock.patch.dict(os.environ, {"FORGE_ALLOW_DIRTY_BINARY": "1"}):
            with contextlib.redirect_stderr(io.StringIO()):
                code = l1.main(["--model", "openai/m", "--no-allow-dirty-binary"])
            self.assertEqual(code, 2)
            self.assertFalse(captured["allow_dirty"])

        captured.clear()
        with mock.patch.object(
            l2.common, "validate_forge_entry_gate", side_effect=fake_gate
        ), mock.patch.dict(os.environ, {"FORGE_ALLOW_DIRTY_BINARY": "1"}):
            with contextlib.redirect_stderr(io.StringIO()):
                code = l2.main(["--model", "openai/m"])
            self.assertEqual(code, 2)
            self.assertTrue(captured["allow_dirty"])


class MultiSweSubsetTests(unittest.TestCase):
    REQUIRED_REPOS = {
        "vuejs/core",
        "cli/cli",
        "ponylang/ponyc",
        "fasterxml/jackson-databind",
        "fmtlib/fmt",
        "BurntSushi/ripgrep",
        "catchorg/Catch2",
        "iamkun/dayjs",
    }

    def test_subset_shape_provenance_and_repo_coverage(self):
        path = common.REPO_ROOT / "docs" / "eval-baselines" / "multi-swe-l1-subset.json"
        data = json.loads(path.read_text(encoding="utf-8"))
        tasks = data["tasks"]
        self.assertGreaterEqual(len(tasks), 30)
        self.assertLessEqual(len(tasks), 50)
        self.assertEqual(data["dataset"], "multi-swe-flash")
        self.assertEqual(data["agent"], common.FORGE_AGENT)
        self.assertEqual(data["agent_kwargs"]["max_turns"], 16)
        self.assertTrue(data["provenance"]["source_report"])
        self.assertTrue(data["provenance"]["selection_rule"])

        names = [t["task"] for t in tasks]
        self.assertEqual(len(names), len(set(names)))
        self.assertTrue(all(name.startswith("multi-swe-") for name in names))
        repos = {t["repo"] for t in tasks}
        self.assertEqual(repos, self.REQUIRED_REPOS)
        self.assertEqual(data["selection"]["task_count"], len(tasks))
        self.assertEqual(set(data["selection"]["repo_quotas"]), self.REQUIRED_REPOS)

        for entry in tasks:
            self.assertIn(entry["status"], {"PASS", "FAIL"})
            self.assertIn(entry["baseline_status"], {"passed", "failed"})
            self.assertTrue(entry["language"])
            self.assertTrue(entry["link"].startswith("https://github.com/"))
            self.assertTrue(entry["repo"].lower() in entry["task"].lower().replace("__", "/"))
        summary = data["summary"]
        passed = sum(1 for t in tasks if t["status"] == "PASS")
        self.assertEqual(summary["tasks"], len(tasks))
        self.assertEqual(summary["passed"], passed)
        self.assertEqual(summary["failed"], len(tasks) - passed)
        self.assertEqual(sum(summary["by_repo"][r]["tasks"] for r in self.REQUIRED_REPOS), len(tasks))
        self.assertGreater(summary["forge_own_issue_failures"], 0)


if __name__ == "__main__":
    unittest.main()
