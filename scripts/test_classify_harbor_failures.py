import json
import sys
import tempfile
import unittest
from pathlib import Path

SCRIPTS_DIR = Path(__file__).resolve().parent
if str(SCRIPTS_DIR) not in sys.path:
    sys.path.insert(0, str(SCRIPTS_DIR))

import classify_harbor_failures as classify  # noqa: E402


def write_json(path: Path, payload) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(payload), encoding="utf-8")


def make_trial(
    job_dir: Path,
    task: str,
    *,
    reward=0.0,
    exception_type=None,
    exception_message="",
    usage=None,
    log_text=None,
    exception_text=None,
    timing=True,
    suffix="abc",
):
    trial_dir = job_dir / f"{task}__{suffix}"
    (trial_dir / "agent").mkdir(parents=True, exist_ok=True)
    result = {
        "task_name": task,
        "trial_name": f"{task}__{suffix}",
        "verifier_result": {"rewards": {"reward": reward}},
        "exception_info": None,
        "agent_result": {"n_input_tokens": 10, "n_output_tokens": 5, "cost_usd": 0.001},
        "started_at": "2026-12-15T10:00:00Z",
        "finished_at": "2026-12-15T10:01:00Z",
    }
    if timing:
        result["agent_execution"] = {
            "started_at": "2026-12-15T10:00:05Z",
            "finished_at": "2026-12-15T10:00:35Z",
        }
    if exception_type:
        result["exception_info"] = {
            "exception_type": exception_type,
            "exception_message": exception_message,
        }
    write_json(trial_dir / "result.json", result)
    if usage is not None:
        write_json(trial_dir / "agent" / "forge-usage.json", usage)
    if log_text is not None:
        (trial_dir / "agent" / "forge.log").write_text(log_text, encoding="utf-8")
    if exception_text is not None:
        (trial_dir / "exception.txt").write_text(exception_text, encoding="utf-8")
    return trial_dir


def make_job(root: Path, name: str = "2026-12-15__10-00-00") -> Path:
    job = root / name
    job.mkdir(parents=True, exist_ok=True)
    write_json(
        job / "result.json",
        {"schema_version": 1, "n_total_trials": 0, "stats": {"n_completed_trials": 0}},
    )
    return job


class ClassifyTrialTests(unittest.TestCase):
    def test_pass_and_pass_with_max_turns(self):
        with tempfile.TemporaryDirectory() as tmp:
            job = make_job(Path(tmp))
            make_trial(
                job,
                "pass-task",
                reward=1.0,
                exception_type="NonZeroAgentExitCodeError",
                exception_message="Command failed (exit 1): forge --max-turns 64 ...",
                usage={"input_tokens": 100, "output_tokens": 20, "cost_usd": 0.5, "error": "max turns exceeded"},
                log_text="[tool] bash\n[tool] write_file\ndone\n",
            )
            records, _ = classify.collect_records([job])
            rec = records[0]
            self.assertEqual(rec["category"], "passed")
            self.assertIn("max_turns", rec["signals"])
            self.assertEqual(rec["input_tokens"], 100)
            self.assertEqual(rec["output_tokens"], 20)
            self.assertAlmostEqual(rec["cost_usd"], 0.5)
            self.assertEqual(rec["duration_sec"], 30.0)
            self.assertEqual(rec["tool_calls_logged"], 2)

            report = classify.summarize(records)
            self.assertEqual(report["totals"]["passed"], 1)
            self.assertEqual(report["totals"]["pass_at_1"], 100.0)
            self.assertEqual(report["pass_with_max_turns"], ["pass-task"])

    def test_max_turns_from_usage_error(self):
        with tempfile.TemporaryDirectory() as tmp:
            job = make_job(Path(tmp))
            make_trial(
                job,
                "turns",
                exception_type="NonZeroAgentExitCodeError",
                exception_message="Command failed (exit 1): forge --max-turns 64",
                usage={"error": "max turns exceeded"},
                log_text="[tool] bash\n[error] max turns exceeded\n",
            )
            rec = classify.collect_records([job])[0][0]
            self.assertEqual(rec["category"], "max_turns_exceeded")
            self.assertEqual(rec["reason"], "max turns exceeded")

    def test_cli_max_turns_argument_does_not_misclassify_stream_error(self):
        with tempfile.TemporaryDirectory() as tmp:
            job = make_job(Path(tmp))
            make_trial(
                job,
                "stream",
                exception_type="NonZeroAgentExitCodeError",
                exception_message="Command failed (exit 1): forge -p --max-turns 64 --thinking medium",
                usage={
                    "error": "stream reasoning failed: stream error: OpenKodo: connection lost mid-reply (ECONNRESET)"
                },
                log_text="[tool] bash\n[error] stream reasoning failed: stream error: ECONNRESET\n",
            )
            rec = classify.collect_records([job])[0][0]
            self.assertEqual(rec["category"], "stream_interrupted")
            self.assertNotIn("max_turns", rec["signals"])

    def test_runtime_and_verifier_timeouts(self):
        with tempfile.TemporaryDirectory() as tmp:
            job = make_job(Path(tmp))
            make_trial(
                job,
                "agent-timeout",
                reward=None,
                exception_type="AgentTimeoutError",
                exception_message="Agent execution timed out after 900.0 seconds",
            )
            make_trial(
                job,
                "env-timeout",
                reward=None,
                exception_type="EnvironmentStartTimeoutError",
                exception_message="Environment start timed out after 600.0 seconds",
            )
            make_trial(
                job,
                "verifier-timeout",
                reward=None,
                exception_type="VerifierTimeoutError",
                exception_message="Verifier execution timed out after 900.0 seconds",
            )
            by_task = {r["task"]: r for r in classify.collect_records([job])[0]}
            self.assertEqual(by_task["agent-timeout"]["category"], "runtime_timeout")
            self.assertEqual(by_task["env-timeout"]["category"], "runtime_timeout")
            self.assertIn("environment_start_timeout", by_task["env-timeout"]["signals"])
            self.assertEqual(by_task["verifier-timeout"]["category"], "verifier_timeout")

    def test_verifier_failed_and_environment_error(self):
        with tempfile.TemporaryDirectory() as tmp:
            job = make_job(Path(tmp))
            make_trial(job, "verifier-fail", reward=0.0, usage={"error": ""})
            make_trial(
                job,
                "docker-fail",
                reward=None,
                exception_type="RuntimeError",
                exception_message="Docker compose command failed for environment query-optimize",
            )
            make_trial(
                job,
                "unknown",
                reward=0.0,
                exception_type="NonZeroAgentExitCodeError",
                exception_message="Command failed (exit 1): forge ...",
            )
            by_task = {r["task"]: r for r in classify.collect_records([job])[0]}
            self.assertEqual(by_task["verifier-fail"]["category"], "verifier_failed")
            self.assertEqual(by_task["docker-fail"]["category"], "environment_error")
            self.assertEqual(by_task["unknown"]["category"], "other")

            report = classify.summarize(list(by_task.values()))
            self.assertEqual(report["categories"]["verifier_failed"]["count"], 1)
            self.assertEqual(report["totals"]["failed"], 3)
            md = classify.render_markdown(report)
            self.assertIn("`verifier_failed`", md)
            self.assertIn("`docker-fail`", md)

    def test_find_job_dirs_handles_parent_and_single_job(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            write_json(root / "result.json", {"schema_version": 1, "stats": {}})
            job_a = make_job(root, "2026-12-15__10-00-00")
            job_b = make_job(root, "2026-12-16__10-00-00")
            make_trial(job_a, "task-a")
            jobs = classify.find_job_dirs(root)
            self.assertEqual(jobs, [job_a, job_b])
            self.assertEqual(classify.find_job_dirs(job_a), [job_a])

    def test_main_writes_json_and_markdown(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "jobs"
            job = make_job(root)
            make_trial(job, "ok-task", reward=1.0)
            make_trial(job, "bad-task", reward=0.0)
            json_out = Path(tmp) / "report.json"
            md_out = Path(tmp) / "report.md"
            exit_code = classify.main(
                ["--jobs-dir", str(root), "--json-out", str(json_out), "--md-out", str(md_out)]
            )
            self.assertEqual(exit_code, 0)
            data = json.loads(json_out.read_text(encoding="utf-8"))
            self.assertEqual(data["totals"]["trials"], 2)
            self.assertEqual(data["totals"]["passed"], 1)
            self.assertIn("Harbor 失败归因聚类报告", md_out.read_text(encoding="utf-8"))

    def test_latest_flag_selects_newest_job(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "jobs"
            older = make_job(root, "2026-12-15__10-00-00")
            make_trial(older, "old-task", reward=1.0)
            newer = make_job(root, "2026-12-16__10-00-00")
            make_trial(newer, "new-task", reward=0.0)
            json_out = Path(tmp) / "latest.json"
            classify.main(["--jobs-dir", str(root), "--latest", "--json-out", str(json_out)])
            data = json.loads(json_out.read_text(encoding="utf-8"))
            self.assertEqual(data["totals"]["trials"], 1)
            self.assertEqual(data["trials"][0]["task"], "new-task")


class LLMJudgeHookTests(unittest.TestCase):
    def test_parse_judge_response_handles_fences_and_unknown_category(self):
        parsed = classify.parse_judge_response(
            '```json\n{"category": "max_turns_exceeded", "root_cause": "too many turns", '
            '"suggested_fix": "raise max_turns", "confidence": 0.9}\n```'
        )
        self.assertEqual(parsed["category"], "max_turns_exceeded")
        self.assertEqual(parsed["confidence"], 0.9)
        unknown = classify.parse_judge_response('{"category": "weird", "confidence": 2}')
        self.assertEqual(unknown["category"], "other")
        with self.assertRaises(ValueError):
            classify.parse_judge_response("not json at all")

    def test_judge_failure_with_mock_and_error_capture(self):
        record = {"task": "t", "category": "other"}
        calls = []

        def fake_judge(rec):
            calls.append(rec["task"])
            return {
                "category": "stream_interrupted",
                "root_cause": "mid-stream reset",
                "suggested_fix": "retry stream",
                "confidence": 0.8,
            }

        verdict = classify.judge_failure(record, fake_judge)
        self.assertEqual(verdict["category"], "stream_interrupted")
        self.assertTrue(verdict["ok"])
        self.assertEqual(calls, ["t"])

        def broken_judge(_rec):
            raise RuntimeError("network down")

        failed = classify.judge_failure(record, broken_judge)
        self.assertFalse(failed["ok"])
        self.assertIn("network down", failed["error"])
        self.assertIsNone(classify.judge_failure(record, None))

    def test_apply_llm_judge_only_touches_failures(self):
        report = {
            "failures": [{"task": "a", "category": "other"}, {"task": "b", "category": "other"}],
            "trials": [{"task": "c", "category": "passed"}],
        }

        def judge(rec):
            if rec["task"] == "a":
                return {"category": "other", "root_cause": "x", "confidence": 0.5}
            raise ValueError("bad")

        classify.apply_llm_judge(report, judge)
        self.assertEqual(report["failures"][0]["llm_judge"]["root_cause"], "x")
        self.assertFalse(report["failures"][1]["llm_judge"]["ok"])
        self.assertNotIn("llm_judge", report["trials"][0])

    def test_build_judge_prompt_contains_key_signals(self):
        prompt = classify.build_judge_prompt(
            {
                "task": "t",
                "category": "stream_interrupted",
                "signals": ["stream_error"],
                "usage_error": "stream error",
                "log_error_lines": ["[error] stream error"],
            }
        )
        payload = json.loads(prompt)
        self.assertEqual(payload["task"], "t")
        self.assertEqual(payload["signals"], ["stream_error"])


if __name__ == "__main__":
    unittest.main()
