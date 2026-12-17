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
    verifier_stdout=None,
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
    if verifier_stdout is not None:
        (trial_dir / "verifier").mkdir(parents=True, exist_ok=True)
        (trial_dir / "verifier" / "test-stdout.txt").write_text(
            verifier_stdout, encoding="utf-8"
        )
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

    def test_trial_dirs_require_result_json_and_report_incomplete(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "jobs"
            job = make_job(root)
            make_trial(job, "complete-pass", reward=1.0)
            make_trial(job, "complete-fail", reward=0.0)
            phantom = job / "phantom__abc"
            (phantom / "agent").mkdir(parents=True)
            (phantom / "exception.txt").write_text(
                "Traceback (most recent call last):\n"
                '  File "x.py", line 1, in <module>\n'
                "harbor.trial.errors.AgentTimeoutError: Agent execution timed out after 900.0 seconds\n",
                encoding="utf-8",
            )
            (job / "empty-agent-only__def" / "agent").mkdir(parents=True)

            records, _ = classify.collect_records([job])
            self.assertEqual(
                sorted(r["task"] for r in records), ["complete-fail", "complete-pass"]
            )
            report = classify.summarize(
                records,
                incomplete_dirs=[str(d) for d in classify.find_incomplete_trial_dirs(job)],
            )
            self.assertEqual(report["totals"]["trials"], 2)
            self.assertEqual(report["totals"]["passed"], 1)
            self.assertEqual(report["totals"]["pass_at_1"], 50.0)
            self.assertEqual(report["incomplete_dirs"]["count"], 2)
            self.assertTrue(
                any(d.endswith("phantom__abc") for d in report["incomplete_dirs"]["dirs"])
            )
            md = classify.render_markdown(report)
            self.assertIn("已跳过不完整 trial 目录", md)

            json_out = Path(tmp) / "out.json"
            classify.main(["--jobs-dir", str(root), "--json-out", str(json_out)])
            data = json.loads(json_out.read_text(encoding="utf-8"))
            self.assertEqual(data["totals"]["trials"], 2)
            self.assertEqual(data["incomplete_dirs"]["count"], 2)

    def test_parse_exception_text_skips_traceback_headers(self):
        text = (
            "Traceback (most recent call last):\n"
            '  File "C:\\harbor\\agents\\installed\\base.py", line 1093, in _exec\n'
            "    raise self._classify_exec_error(command, result)\n"
            "harbor.agents.installed.base.NonZeroAgentExitCodeError: Command failed (exit 1): forge\n"
            "stdout: None\n"
            "stderr: None\n"
        )
        etype, message = classify.parse_exception_text(text)
        self.assertEqual(etype, "NonZeroAgentExitCodeError")
        self.assertIn("Command failed (exit 1)", message)

        chained = (
            "Traceback (most recent call last):\n"
            '  File "a.py", line 1, in <module>\n'
            "ValueError: inner\n"
            "\nDuring handling of the above exception, another exception occurred:\n\n"
            "Traceback (most recent call last):\n"
            '  File "b.py", line 2, in <module>\n'
            "ValueError: outer\n"
            "harbor.trial.errors.AgentTimeoutError: Agent execution timed out after 900.0 seconds\n"
        )
        etype, message = classify.parse_exception_text(chained)
        self.assertEqual(etype, "AgentTimeoutError")
        self.assertIn("timed out after 900.0 seconds", message)

        etype, message = classify.parse_exception_text("Command failed with exit code: 1.\n")
        self.assertEqual(etype, "")
        self.assertIn("Command failed with exit code", message)

    def test_exception_txt_fallback_uses_real_exception_type(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "jobs"
            job = make_job(root)
            trial = make_trial(job, "crashed", reward=None, exception_text=None)
            result = json.loads((trial / "result.json").read_text(encoding="utf-8"))
            result["exception_info"] = None
            result["verifier_result"] = {"rewards": {"reward": None}}
            write_json(trial / "result.json", result)
            (trial / "exception.txt").write_text(
                "Traceback (most recent call last):\n"
                '  File "x.py", line 1, in <module>\n'
                "harbor.trial.errors.AgentTimeoutError: Agent execution timed out after 900.0 seconds\n",
                encoding="utf-8",
            )
            rec = classify.collect_records([job])[0][0]
            self.assertEqual(rec["exception_type"], "AgentTimeoutError")
            self.assertNotIn("Traceback", rec["exception_type"])
            self.assertNotIn("Traceback", rec["exception_message"])
            self.assertEqual(rec["category"], "runtime_timeout")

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

    def test_verifier_infra_error_separated_from_verifier_failed(self):
        qemu_stdout = (
            "Get:4 http://deb.debian.org/debian-security bullseye-security/main amd64 Packages [475 kB]\n"
            "Get:1 http://deb.debian.org/debian bullseye/main amd64 libldap-2.4-2 amd64 2.4.57+dfsg-3+deb11u1 [232 kB]\n"
            "Err:2 http://deb.debian.org/debian-security bullseye-security/main amd64 libnghttp2-14 amd64 1.43.0-1+deb11u3\n"
            "  404  Not Found [IP: 198.18.0.107 80]\n"
            "E: Failed to fetch http://deb.debian.org/debian-security/pool/updates/main/c/curl/curl_7.74.0-1.3%2bdeb11u16_amd64.deb  404  Not Found [IP: 198.18.0.107 80]\n"
            "E: Unable to fetch some archives, maybe run apt-get update or try with --fix-missing?\n"
            "/tests/test.sh: line 8: curl: command not found\n"
            "/tests/test.sh: line 10: /root/.local/bin/env: No such file or directory\n"
            "/tests/test.sh: line 19: uvx: command not found\n"
        )
        genuine_stdout = (
            "============================= test session starts ==============================\n"
            "FAILED ../tests/test_outputs.py::test_hello_html_exists\n"
            "E       assert 'TEST PASSED' in '... ❌ TEST FAILED: Web server returned HTTP 404 ...'\n"
        )
        with tempfile.TemporaryDirectory() as tmp:
            job = make_job(Path(tmp))
            make_trial(job, "qemu-alpine-ssh", reward=0.0, verifier_stdout=qemu_stdout)
            make_trial(job, "configure-git-webserver", reward=0.0, verifier_stdout=genuine_stdout)
            make_trial(job, "passed-with-apt-log", reward=1.0, verifier_stdout=qemu_stdout)
            by_task = {r["task"]: r for r in classify.collect_records([job])[0]}

            qemu = by_task["qemu-alpine-ssh"]
            self.assertEqual(qemu["category"], "infra_verifier_error")
            self.assertIn("apt_get_404", qemu["signals"])
            self.assertIn("failed_to_fetch", qemu["signals"])
            self.assertIn("verifier_curl_missing", qemu["signals"])
            self.assertIn("verifier_uvx_missing", qemu["signals"])
            self.assertIn("Failed to fetch", qemu["reason"])

            web = by_task["configure-git-webserver"]
            self.assertEqual(web["category"], "verifier_failed")
            self.assertEqual(web["signals"], [])
            self.assertEqual(by_task["passed-with-apt-log"]["category"], "passed")

            report = classify.summarize(list(by_task.values()))
            self.assertEqual(report["categories"]["infra_verifier_error"]["count"], 1)
            self.assertEqual(
                report["categories"]["infra_verifier_error"]["tasks"], ["qemu-alpine-ssh"]
            )
            self.assertEqual(report["categories"]["verifier_failed"]["count"], 1)
            self.assertEqual(
                report["categories"]["verifier_failed"]["tasks"], ["configure-git-webserver"]
            )
            md = classify.render_markdown(report)
            self.assertIn("`infra_verifier_error`", md)
            self.assertIn("`qemu-alpine-ssh`", md)

    def test_detect_verifier_infra_error_patterns(self):
        self.assertEqual(
            classify.detect_verifier_infra_error(""),
            {"signals": [], "evidence": []},
        )
        failed_fetch = classify.detect_verifier_infra_error(
            "E: Failed to fetch http://deb.debian.org/x.deb  404  Not Found [IP: 1.2.3.4 80]\n"
        )
        self.assertIn("failed_to_fetch", failed_fetch["signals"])
        self.assertIn("apt_get_404", failed_fetch["signals"])

        curl = classify.detect_verifier_infra_error("/tests/test.sh: line 8: curl: command not found\n")
        self.assertEqual(curl["signals"], ["verifier_curl_missing"])
        uvx = classify.detect_verifier_infra_error("/tests/test.sh: line 19: uvx: command not found\n")
        self.assertEqual(uvx["signals"], ["verifier_uvx_missing"])

        http_404 = classify.detect_verifier_infra_error(
            "E       assert 'TEST PASSED' in 'Web server returned HTTP 404'\n"
            "curl: (22) The requested URL returned error: 404\n"
        )
        self.assertEqual(http_404["signals"], [])

    def test_exception_trial_is_not_reclassified_as_verifier_infra(self):
        record = {
            "task": "crashed",
            "reward": 0.0,
            "exception_type": "NonZeroAgentExitCodeError",
            "exception_message": "Command failed (exit 1): forge",
            "verifier_infra": {"signals": ["verifier_curl_missing"], "evidence": ["curl: command not found"]},
        }
        category, signals, _reason = classify.classify_trial(record)
        self.assertNotEqual(category, "infra_verifier_error")
        self.assertIn("verifier_curl_missing", signals)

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
