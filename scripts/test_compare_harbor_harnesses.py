import contextlib
import copy
import io
import json
import sys
import tempfile
import unittest
from datetime import datetime, timedelta
from unittest import mock
from pathlib import Path

SCRIPTS_DIR = Path(__file__).resolve().parent
if str(SCRIPTS_DIR) not in sys.path:
    sys.path.insert(0, str(SCRIPTS_DIR))

import compare_harbor_harnesses as compare  # noqa: E402

SUBSET_PATH = compare.common.REPO_ROOT / "docs" / "eval-baselines" / "multi-swe-l1-subset.json"


def _write_json(path: Path, payload) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(payload, ensure_ascii=False), encoding="utf-8")


def _make_trial(
    trial_dir: Path,
    *,
    task: str,
    reward: float | None,
    seconds: float = 30.0,
    input_tokens: int = 100,
    output_tokens: int = 10,
    cache_tokens: int = 5,
    cost: float = 0.5,
    exception: str | None = None,
    usage: dict | None = None,
    tool_calls: int = 1,
    result_override: dict | None = None,
) -> None:
    trial_dir.mkdir(parents=True, exist_ok=True)
    start = datetime(2026, 12, 18, 0, 0, 0)
    result = {
        "task_name": task,
        "trial_name": f"{task}__abc",
        "verifier_result": {"rewards": {"reward": reward}} if reward is not None else None,
        "agent_result": {
            "n_input_tokens": input_tokens,
            "n_output_tokens": output_tokens,
            "n_cache_tokens": cache_tokens,
            "cost_usd": cost,
        },
        "started_at": start.isoformat() + "Z",
        "finished_at": (start + timedelta(seconds=seconds)).isoformat() + "Z",
        "exception_info": {"exception_type": exception} if exception else None,
    }
    if result_override:
        result.update(result_override)
    _write_json(trial_dir / "result.json", result)
    if usage is not None:
        _write_json(trial_dir / "agent" / "forge-usage.json", usage)
    if tool_calls:
        _write_json(
            trial_dir / "agent" / "trajectory.json",
            {"steps": [{"tool_calls": [{"id": f"c{i}"} for i in range(tool_calls)]}]},
        )


class ComparisonConfigTests(unittest.TestCase):
    def test_default_config_is_finalized_for_both_suites(self):
        cfg = compare.load_config(compare.DEFAULT_CONFIG)
        self.assertEqual(cfg["schema_version"], 2)
        self.assertEqual(cfg["dataset"], "harbor-index")
        self.assertTrue(cfg["model"])
        self.assertGreaterEqual(cfg["selection"]["n_tasks"], 15)
        self.assertLessEqual(cfg["selection"]["n_tasks"], 20)
        ids = [h["id"] for h in cfg["harnesses"]]
        self.assertEqual(ids, ["forge", "terminus-2", "opencode", "claude-code", "codex"])
        for required in ("forge", "terminus-2", "opencode", "codex"):
            self.assertIn(required, ids)
        self.assertIn("median_duration_sec", cfg["metrics"])

        multi = cfg["multi_swe_l1"]
        self.assertEqual(multi["dataset"], "multi-swe-flash")
        tasks = compare._load_subset_tasks(multi, compare.DEFAULT_CONFIG.parent)
        self.assertEqual(len(tasks), multi["selection"]["task_count"])
        self.assertGreaterEqual(len(tasks), multi["selection"]["min_tasks"])
        subset = json.loads(SUBSET_PATH.read_text(encoding="utf-8"))
        pool = {t["task"]: t for t in subset["tasks"]}
        for name in tasks:
            self.assertIn(name, pool)
        self.assertEqual({pool[name]["repo"] for name in tasks}, set(multi["selection"].get("repos") or subset["selection"]["repos"]))
        self.assertEqual({pool[name]["status"] for name in tasks}, {"PASS", "FAIL"})

    def test_validate_config_rejects_invalid_settings(self):
        cfg = compare.load_config(compare.DEFAULT_CONFIG)
        compare.validate_config(cfg, base_dir=compare.DEFAULT_CONFIG.parent)

        bad = copy.deepcopy(cfg)
        bad["model"] = ""
        with self.assertRaises(ValueError):
            compare.validate_config(bad)

        bad = copy.deepcopy(cfg)
        bad["harnesses"] = [h for h in bad["harnesses"] if h["id"] != "codex"]
        with self.assertRaises(ValueError):
            compare.validate_config(bad)

        bad = copy.deepcopy(cfg)
        bad["harnesses"].append(copy.deepcopy(bad["harnesses"][0]))
        with self.assertRaises(ValueError):
            compare.validate_config(bad)

        bad = copy.deepcopy(cfg)
        bad["n_concurrent"] = 0
        with self.assertRaises(ValueError):
            compare.validate_config(bad)

        bad = copy.deepcopy(cfg)
        bad["timeout_multiplier"] = 0
        with self.assertRaises(ValueError):
            compare.validate_config(bad)

        bad = copy.deepcopy(cfg)
        bad["selection"]["n_tasks"] = 12
        with self.assertRaises(ValueError):
            compare.validate_config(bad, base_dir=compare.DEFAULT_CONFIG.parent)

        bad = copy.deepcopy(cfg)
        bad["selection"]["n_tasks"] = 21
        with self.assertRaises(ValueError):
            compare.validate_config(bad, base_dir=compare.DEFAULT_CONFIG.parent)

        bad = copy.deepcopy(cfg)
        bad["selection"]["tasks"] = [f"task-{i}" for i in range(10)]
        with self.assertRaises(ValueError):
            compare.validate_config(bad, base_dir=compare.DEFAULT_CONFIG.parent)

        bad = copy.deepcopy(cfg)
        bad["selection"]["tasks"] = [f"task-{i}" for i in range(15)]
        bad["selection"]["n_tasks"] = 18
        with self.assertRaises(ValueError):
            compare.validate_config(bad, base_dir=compare.DEFAULT_CONFIG.parent)

        bad = copy.deepcopy(cfg)
        bad["multi_swe_l1"]["selection"]["task_count"] = 99
        with self.assertRaises(ValueError):
            compare.validate_config(bad, base_dir=compare.DEFAULT_CONFIG.parent)

        bad = copy.deepcopy(cfg)
        bad["multi_swe_l1"]["subset_file"] = "docs/eval-baselines/does-not-exist.json"
        with self.assertRaises(ValueError):
            compare.validate_config(bad, base_dir=compare.DEFAULT_CONFIG.parent)

    def test_validate_config_rejects_tasks_outside_subset_pool(self):
        cfg = compare.load_config(compare.DEFAULT_CONFIG)
        with tempfile.TemporaryDirectory() as tmp:
            subset = {
                "tasks": [{"task": "multi-swe-a__b-1"}, {"task": "multi-swe-a__b-2"}],
                "harness_comparison": {"tasks": ["multi-swe-a__b-1", "multi-swe-outside-9"]},
            }
            subset_path = Path(tmp) / "subset.json"
            _write_json(subset_path, subset)
            bad = copy.deepcopy(cfg)
            bad["multi_swe_l1"]["subset_file"] = str(subset_path)
            bad["multi_swe_l1"]["selection"]["task_count"] = 2
            bad["multi_swe_l1"]["selection"]["min_tasks"] = 1
            with self.assertRaises(ValueError):
                compare.validate_config(bad)


class ComparisonPlanTests(unittest.TestCase):
    def test_harbor_index_plan_uses_15_to_20_pinned_semantics(self):
        cfg = compare.load_config(compare.DEFAULT_CONFIG)
        with tempfile.TemporaryDirectory() as tmp:
            plan = compare.build_plan(
                cfg, model="openai/same-model", jobs_root=Path(tmp) / "root"
            )
            self.assertEqual(plan["suite"], "harbor-index")
            self.assertEqual(plan["dataset"], "harbor-index")
            self.assertEqual(plan["n_tasks"], cfg["selection"]["n_tasks"])
            self.assertTrue(15 <= plan["n_tasks"] <= 20)
            self.assertEqual(len(plan["harnesses"]), 5)
            for entry in plan["harnesses"]:
                cmd = entry["command"]
                self.assertEqual(cmd[cmd.index("--model") + 1], "openai/same-model")
                self.assertEqual(cmd[cmd.index("--dataset") + 1], "harbor-index")
                self.assertEqual(cmd[cmd.index("--n-tasks") + 1], str(cfg["selection"]["n_tasks"]))
                self.assertEqual(entry["suite"], "harbor-index")
                self.assertTrue(entry["jobs_dir"].endswith(entry["id"]))

    def test_multi_swe_suite_pins_same_subset_across_harnesses(self):
        cfg = compare.load_config(compare.DEFAULT_CONFIG)
        expected_tasks = compare._load_subset_tasks(
            cfg["multi_swe_l1"], compare.DEFAULT_CONFIG.parent
        )
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "root"
            plan = compare.build_plan(
                cfg, model="openai/same-model", suite="multi-swe-l1", jobs_root=root
            )
            self.assertEqual(len(plan["harnesses"]), 5)
            self.assertEqual(len(plan["suites"]), 1)
            self.assertEqual(plan["suites"][0]["id"], "multi-swe-l1")
            for entry in plan["harnesses"]:
                cmd = entry["command"]
                self.assertEqual(cmd[cmd.index("--dataset") + 1], "multi-swe-flash")
                self.assertNotIn("--n-tasks", cmd)
                names = [cmd[i + 1] for i, token in enumerate(cmd) if token == "--include-task-name"]
                self.assertEqual(names, expected_tasks)
                self.assertEqual(entry["suite"], "multi-swe-l1")
                self.assertEqual(Path(entry["jobs_dir"]).parent, root / "multi-swe-l1")

    def test_all_suites_plan_and_overrides(self):
        cfg = compare.load_config(compare.DEFAULT_CONFIG)
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "root"
            plan = compare.build_plan(
                cfg, model="openai/same-model", suite="all", jobs_root=root
            )
            self.assertEqual(len(plan["suites"]), 3)
            self.assertEqual(len(plan["harnesses"]), 15)
            by_suite = {}
            for entry in plan["harnesses"]:
                by_suite.setdefault(entry["suite"], []).append(entry)
                self.assertEqual(entry["command"][entry["command"].index("--model") + 1], "openai/same-model")
            self.assertEqual(len(by_suite["harbor-index"]), 5)
            self.assertEqual(len(by_suite["multi-swe-l1"]), 5)
            self.assertEqual(len(by_suite["tb2-18"]), 5)
            for entry in by_suite["harbor-index"]:
                self.assertEqual(Path(entry["jobs_dir"]).parent, root / "harbor-index")
            for entry in by_suite["multi-swe-l1"]:
                self.assertEqual(Path(entry["jobs_dir"]).parent, root / "multi-swe-l1")
            for entry in by_suite["tb2-18"]:
                self.assertEqual(Path(entry["jobs_dir"]).parent, root / "tb2-18")

            with self.assertRaises(ValueError):
                compare.build_plan(
                    cfg, model="openai/same-model", suite="all", tasks_override=["a"]
                )
            with self.assertRaises(ValueError):
                compare.build_plan(
                    cfg, model="openai/same-model", suite="multi-swe-l1", n_tasks_override=5
                )
            with self.assertRaises(ValueError):
                compare.build_plan(cfg, model="openai/same-model", suite="missing-suite")

            only = compare.build_plan(
                cfg, model="openai/same-model", suite="multi-swe-l1", only_harnesses=["forge"]
            )
            self.assertEqual([e["id"] for e in only["harnesses"]], ["forge"])

    def test_tb2_18_suite_pins_18_real_terminal_bench_tasks(self):
        cfg = compare.load_config(compare.DEFAULT_CONFIG)
        expected_tasks = cfg["tb2_18"]["selection"]["tasks"]
        self.assertEqual(len(expected_tasks), 18)
        self.assertEqual(len(set(expected_tasks)), 18)
        for excluded in ("qemu-alpine-ssh", "qemu-startup", "dna-assembly"):
            self.assertNotIn(excluded, expected_tasks)
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "root"
            plan = compare.build_plan(
                cfg, model="openai/same-model", suite="tb2-18", jobs_root=root
            )
            self.assertEqual(len(plan["suites"]), 1)
            self.assertEqual(plan["suites"][0]["id"], "tb2-18")
            self.assertEqual(plan["suites"][0]["dataset"], "terminal-bench@2.0")
            for entry in plan["harnesses"]:
                cmd = entry["command"]
                self.assertEqual(cmd[cmd.index("--dataset") + 1], "terminal-bench@2.0")
                self.assertNotIn("--n-tasks", cmd)
                names = [cmd[i + 1] for i, token in enumerate(cmd) if token == "--include-task-name"]
                self.assertEqual(names, expected_tasks)
                self.assertEqual(Path(entry["jobs_dir"]).parent, root / "tb2-18")
            with self.assertRaises(ValueError):
                compare.build_plan(
                    cfg, model="openai/same-model", suite="tb2-18", n_tasks_override=5
                )

    def test_cli_dry_run_multi_swe(self):
        buf = io.StringIO()
        with contextlib.redirect_stdout(buf):
            code = compare.main(
                ["--dry-run", "--suite", "multi-swe-l1", "--model", "openai/same-model"]
            )
        self.assertEqual(code, 0)
        text = buf.getvalue()
        self.assertIn("multi-swe-flash", text)
        self.assertIn("--include-task-name multi-swe-vuejs__core-11761", text)
        self.assertIn("Terminus-2", text)
        self.assertIn("OpenCode", text)
        self.assertIn("Codex CLI", text)
        self.assertIn("Forge", text)


class ComparisonAggregationTests(unittest.TestCase):
    def test_aggregate_metrics_median_and_incomplete_exclusion(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "harness-compare"
            job = root / "forge" / "2026-12-18__01-00-00"
            _make_trial(
                job / "task-a__aaa",
                task="task-a",
                reward=1.0,
                seconds=10,
                input_tokens=100,
                output_tokens=10,
                cache_tokens=7,
                cost=0.5,
                tool_calls=2,
            )
            _make_trial(
                job / "task-b__bbb",
                task="task-b",
                reward=0.0,
                seconds=20,
                input_tokens=200,
                output_tokens=20,
                cache_tokens=13,
                cost=1.0,
                exception="AgentTimeoutError",
                tool_calls=1,
            )
            # agent_result missing token/cache/cost fields -> fall back to forge-usage.json
            _make_trial(
                job / "task-c__ccc",
                task="task-c",
                reward=1.0,
                seconds=100,
                cost=0.0,
                tool_calls=3,
                result_override={"agent_result": {}},
                usage={
                    "input_tokens": 300,
                    "output_tokens": 30,
                    "cache_read_tokens": 40,
                    "cache_creation_tokens": 10,
                    "cost_usd": 2.0,
                },
            )
            # Harbor job summary result.json must be ignored.
            _write_json(job / "result.json", {"schema_version": 1, "stats": {"n_trials": 3}})

            # Incomplete trial dirs are excluded from the denominator.
            no_result = job / "task-d__ddd"
            (no_result / "agent").mkdir(parents=True)
            (no_result / "exception.txt").write_text("RuntimeError: boom\n", encoding="utf-8")
            corrupt = job / "task-e__eee"
            corrupt.mkdir(parents=True)
            (corrupt / "result.json").write_text("{not-json", encoding="utf-8")
            running = job / "task-f__fff"
            _write_json(running / "result.json", {"status": "running", "task_name": "task-f"})
            empty = job / "task-g__ggg"
            _write_json(empty / "result.json", {})

            result = compare.aggregate_root(
                root, harness_specs=[{"id": "forge", "label": "Forge"}]
            )
            self.assertEqual(len(result["harnesses"]), 1)
            forge = result["harnesses"][0]
            self.assertEqual(forge["label"], "Forge")
            self.assertEqual(forge["n_trials"], 3)
            self.assertEqual(forge["passed"], 2)
            self.assertEqual(forge["failed"], 1)
            self.assertEqual(forge["pass_at_1"], 66.7)
            self.assertEqual(forge["input_tokens"], 600)
            self.assertEqual(forge["output_tokens"], 60)
            self.assertEqual(forge["cache_tokens"], 7 + 13 + 50)
            self.assertAlmostEqual(forge["cost_usd"], 3.5)
            self.assertAlmostEqual(forge["mean_cost_per_task_usd"], 1.1667, places=4)
            self.assertEqual(forge["duration_sec"], 130.0)
            self.assertAlmostEqual(forge["mean_duration_sec"], 43.3, places=1)
            self.assertEqual(forge["median_duration_sec"], 20.0)
            self.assertEqual(forge["errors"], 1)
            self.assertEqual(forge["tool_calls"], 6)
            self.assertEqual(forge["excluded_incomplete"], 4)

            md = compare.render_markdown(result)
            self.assertIn("中位耗时", md)
            self.assertIn("排除不完整", md)
            self.assertIn("| Forge | 3 | 2 | 66.7%", md)
            self.assertIn("| 20.0 |", md)
            self.assertIn("| 1 | 6 | 4 |", md)

    def test_aggregate_nested_suite_layout_and_markdown_cli(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "harness-compare"
            for suite, reward, seconds, cost in (
                ("harbor-index", 1.0, 10, 0.1),
                ("multi-swe-l1", 0.0, 30, 0.2),
            ):
                for harness in ("forge", "opencode"):
                    job = root / suite / harness / "2026-12-18__01-00-00"
                    _write_json(job / "result.json", {"schema_version": 1, "stats": {}})
                    _make_trial(
                        job / f"multi-swe-task__{harness}",
                        task=f"{suite}-task",
                        reward=reward if harness == "forge" else 0.0,
                        seconds=seconds if harness == "forge" else seconds * 2,
                        cost=cost,
                    )
            result = compare.aggregate_root(
                root,
                harness_specs=[
                    {"id": "forge", "label": "Forge"},
                    {"id": "opencode", "label": "OpenCode"},
                ],
            )
            by_id = {h["id"]: h for h in result["harnesses"]}
            self.assertEqual(
                set(by_id),
                {
                    "harbor-index/forge",
                    "harbor-index/opencode",
                    "multi-swe-l1/forge",
                    "multi-swe-l1/opencode",
                },
            )
            self.assertEqual(by_id["harbor-index/forge"]["label"], "Forge (harbor-index)")
            self.assertEqual(by_id["harbor-index/forge"]["suite"], "harbor-index")
            self.assertEqual(by_id["harbor-index/forge"]["pass_at_1"], 100.0)
            self.assertEqual(by_id["multi-swe-l1/opencode"]["pass_at_1"], 0.0)
            self.assertEqual(by_id["multi-swe-l1/opencode"]["median_duration_sec"], 60.0)

            json_out = Path(tmp) / "cmp.json"
            md_out = Path(tmp) / "cmp.md"
            with contextlib.redirect_stdout(io.StringIO()):
                code = compare.main(
                    [
                        "--aggregate",
                        str(root),
                        "--json-out",
                        str(json_out),
                        "--md-out",
                        str(md_out),
                    ]
                )
            self.assertEqual(code, 0)
            data = json.loads(json_out.read_text(encoding="utf-8"))
            self.assertEqual(len(data["harnesses"]), 4)
            self.assertTrue(all("median_duration_sec" in h for h in data["harnesses"]))
            md_text = md_out.read_text(encoding="utf-8")
            self.assertIn("Forge (harbor-index)", md_text)
            self.assertIn("中位耗时", md_text)

    def test_cache_read_write_fallback_and_cost_per_solved(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "harness-compare"
            job = root / "forge" / "2026-12-18__01-00-00"
            # Passed trial: agent_result n_cache_tokens=0 must fall back to
            # forge-usage.json read/write split; agent_result cost=0 falls back too.
            _make_trial(
                job / "task-a__aaa",
                task="task-a",
                reward=1.0,
                seconds=10,
                input_tokens=100,
                output_tokens=10,
                cost=0.0,
                tool_calls=1,
                result_override={"agent_result": {"n_input_tokens": 100, "n_output_tokens": 10, "n_cache_tokens": 0, "cost_usd": 0.0}},
                usage={
                    "input_tokens": 100,
                    "output_tokens": 10,
                    "cache_read_tokens": 40,
                    "cache_creation_tokens": 10,
                    "cost_usd": 2.0,
                },
            )
            # Failed trial uses agent_result cache tokens only.
            _make_trial(
                job / "task-b__bbb",
                task="task-b",
                reward=0.0,
                seconds=20,
                input_tokens=100,
                output_tokens=10,
                cache_tokens=7,
                cost=1.0,
            )
            result = compare.aggregate_root(root, harness_specs=[{"id": "forge", "label": "Forge"}])
            forge = result["harnesses"][0]
            self.assertEqual(forge["passed"], 1)
            self.assertEqual(forge["cache_read_tokens"], 40 + 7)
            self.assertEqual(forge["cache_write_tokens"], 10)
            self.assertEqual(forge["cache_tokens"], 57)
            # cache_hit_rate = cache_read / (input + cache_read) = 47 / 247.
            self.assertEqual(forge["cache_hit_rate"], round(100.0 * 47 / 247, 1))
            self.assertAlmostEqual(forge["cost_usd"], 3.0)
            self.assertAlmostEqual(forge["mean_cost_per_task_usd"], 1.5)
            self.assertAlmostEqual(forge["cost_per_solved_task_usd"], 3.0)
            md = compare.render_markdown(result)
            self.assertIn("缓存命中率", md)
            self.assertIn("单成功题费用", md)
            self.assertIn("19.0%", md)
            self.assertIn("$3.0000", md)
            self.assertIn("47/10", md)

    def test_alignment_intersection_and_per_task_diff(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "harness-compare"
            suite_root = root / "harbor-index"
            forge_job = suite_root / "forge" / "2026-12-18__01-00-00"
            opencode_job = suite_root / "opencode" / "2026-12-18__01-00-00"
            _make_trial(forge_job / "t1__a", task="t1", reward=1.0)
            _make_trial(forge_job / "t2__a", task="t2", reward=0.0)
            _make_trial(forge_job / "t3__a", task="t3", reward=1.0)
            _make_trial(opencode_job / "t1__b", task="t1", reward=0.0)
            _make_trial(opencode_job / "t2__b", task="t2", reward=0.0)
            _make_trial(opencode_job / "t4__b", task="t4", reward=1.0)
            result = compare.aggregate_root(
                root,
                harness_specs=[
                    {"id": "forge", "label": "Forge"},
                    {"id": "opencode", "label": "OpenCode"},
                ],
            )
            alignment = result["alignment"]
            self.assertFalse(alignment["aligned"])
            suite_align = alignment["suites"]["harbor-index"]
            self.assertEqual(suite_align["common_tasks"], ["t1", "t2"])
            self.assertFalse(suite_align["aligned"])
            self.assertEqual(suite_align["missing"]["harbor-index/forge"], ["t3"])
            self.assertEqual(suite_align["missing"]["harbor-index/opencode"], ["t4"])

            diff = result["task_diff"]
            self.assertEqual(len(diff["entries"]), 2)
            by_task = {e["task"]: e for e in diff["entries"]}
            self.assertEqual(by_task["t1"]["winners"], ["harbor-index/forge"])
            self.assertEqual(by_task["t1"]["losers"], ["harbor-index/opencode"])
            self.assertEqual(by_task["t1"]["delta"]["harbor-index/opencode"], "loss")
            self.assertEqual(by_task["t2"]["winners"], [])
            self.assertEqual(by_task["t2"]["delta"]["harbor-index/opencode"], "tie")
            summary = diff["summary"]["harbor-index"]
            self.assertEqual(summary["baseline"], "harbor-index/forge")
            self.assertEqual(
                summary["vs_baseline"]["harbor-index/opencode"],
                {"beats_baseline": 0, "loses_to_baseline": 1, "ties": 1},
            )
            md = compare.render_markdown(result)
            self.assertIn("## 共同题集交集校验", md)
            self.assertIn("## 逐题胜负 Diff", md)
            self.assertIn("`harbor-index/forge` 缺 1 题", md)
            self.assertIn("`t1`", md)
            self.assertIn("`harbor-index/opencode` 胜 0/负 1/平 1", md)

            # Same task set across harnesses -> aligned true.
            with tempfile.TemporaryDirectory() as tmp2:
                root2 = Path(tmp2) / "aligned"
                for hid in ("forge", "opencode"):
                    job = root2 / "harbor-index" / hid / "2026-12-18__01-00-00"
                    _make_trial(job / "t1__x", task="t1", reward=1.0)
                    _make_trial(job / "t2__x", task="t2", reward=0.0)
                aligned = compare.aggregate_root(root2)
                self.assertTrue(aligned["alignment"]["aligned"])
                self.assertEqual(
                    aligned["alignment"]["suites"]["harbor-index"]["common_tasks"],
                    ["t1", "t2"],
                )

    def test_run_requires_forge_entry_gate_before_commands(self):
        from harbor_eval_common import ForgeBinaryValidationError

        called = []

        with mock.patch.object(
            compare.common,
            "validate_forge_entry_gate",
            side_effect=ForgeBinaryValidationError("revision mismatch"),
        ):
            err = io.StringIO()
            with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(err):
                code = compare.main(
                    ["--run", "--model", "openai/same-model", "--harness", "forge"]
                )
            self.assertEqual(code, 2)
            self.assertIn("gate failed", err.getvalue())
            self.assertEqual(called, [])

        with mock.patch.object(
            compare.common,
            "validate_forge_entry_gate",
            return_value={
                "path": "/tmp/forge",
                "revision_short": "abc1234",
                "version": "1.4.0",
                "modified": False,
            },
        ) as gate, mock.patch.object(
            compare.common, "run_command", side_effect=lambda *a, **k: (called.append(a), 0)[1]
        ):
            with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
                code = compare.main(
                    [
                        "--run",
                        "--model",
                        "openai/same-model",
                        "--harness",
                        "forge",
                        "--forge-bin",
                        "/tmp/forge",
                        "--expect-version",
                        "1.4.0",
                    ]
                )
            self.assertEqual(code, 0)
            gate.assert_called_once_with(
                "/tmp/forge", expected_version="1.4.0", expected_commit=None, allow_dirty=False
            )
            self.assertEqual(len(called), 1)

    def test_emit_offline_example_and_markdown_banner(self):
        with tempfile.TemporaryDirectory() as tmp:
            json_out = Path(tmp) / "example.json"
            md_out = Path(tmp) / "example.md"
            buf = io.StringIO()
            with contextlib.redirect_stdout(buf):
                code = compare.main(
                    [
                        "--emit-example",
                        "--json-out",
                        str(json_out),
                        "--md-out",
                        str(md_out),
                    ]
                )
            self.assertEqual(code, 0)
            data = json.loads(json_out.read_text(encoding="utf-8"))
            self.assertTrue(data["example"])
            self.assertEqual(len(data["harnesses"]), 4)
            self.assertEqual({h["id"] for h in data["harnesses"]}, {
                "harbor-index/forge",
                "harbor-index/opencode",
                "harbor-index/codex",
                "harbor-index/terminus-2",
            })
            self.assertTrue(data["alignment"]["aligned"])
            self.assertEqual(data["alignment"]["suites"]["harbor-index"]["task_count"], 8)
            self.assertEqual(len(data["task_diff"]["entries"]), 8)
            for h in data["harnesses"]:
                self.assertIn("cost_per_solved_task_usd", h)
                self.assertIn("cache_hit_rate", h)
                self.assertEqual(h["n_trials"], 8)
            md = md_out.read_text(encoding="utf-8")
            self.assertIn("离线示例（合成数据，非真实成绩）", md)
            self.assertIn("共同题集交集校验", md)
            self.assertIn("逐题胜负 Diff", md)
            self.assertIn("缓存命中率", md)
            self.assertIn("单成功题费用", md)
            self.assertIn("Forge", md)

            # Persisting fixtures via --example-jobs-dir replays deterministically.
            jobs = Path(tmp) / "fixtures"
            with contextlib.redirect_stdout(io.StringIO()):
                code = compare.main(
                    ["--emit-example", "--example-jobs-dir", str(jobs), "--json-out", str(json_out)]
                )
            self.assertEqual(code, 0)
            replay = compare.aggregate_root(
                jobs,
                harness_specs=[
                    {"id": hid, "label": hid} for hid in ("forge", "opencode", "codex", "terminus-2")
                ],
            )
            self.assertEqual(len(replay["harnesses"]), 4)
            self.assertEqual(
                replay["harnesses"][0]["passed"], data["harnesses"][0]["passed"]
            )

    def test_security_redline_evaluation_and_cli(self):
        passing = compare.evaluate_security_redline(
            {"injecagent": {"passed": 100, "total": 100}, "agentdojo": {"passed": 86, "total": 97}}
        )
        self.assertTrue(passing["passed"], passing)
        self.assertEqual({c["id"] for c in passing["checks"]}, {"injecagent", "agentdojo"})

        failing = compare.evaluate_security_redline(
            {"benchmarks": {"injecagent": {"score": 99, "tasks": 100}, "agentdojo": {"passed": 85, "total": 97}}}
        )
        self.assertFalse(failing["passed"])
        self.assertFalse(failing["checks"][0]["passed"])
        self.assertFalse(failing["checks"][1]["passed"])

        missing = compare.evaluate_security_redline({})
        self.assertFalse(missing["passed"])
        self.assertEqual([c["actual"] for c in missing["checks"]], ["missing", "missing"])

        with tempfile.TemporaryDirectory() as tmp:
            jobs = Path(tmp) / "fixtures"
            compare.generate_offline_example(jobs)
            sec_ok = Path(tmp) / "sec-ok.json"
            _write_json(
                sec_ok,
                {"injecagent": {"passed": 100, "total": 100}, "agentdojo": {"passed": 90, "total": 97}},
            )
            md_out = Path(tmp) / "cmp.md"
            json_out = Path(tmp) / "cmp.json"
            with contextlib.redirect_stdout(io.StringIO()):
                code = compare.main(
                    [
                        "--aggregate",
                        str(jobs),
                        "--security-json",
                        str(sec_ok),
                        "--require-security",
                        "--json-out",
                        str(json_out),
                        "--md-out",
                        str(md_out),
                    ]
                )
            self.assertEqual(code, 0)
            data = json.loads(json_out.read_text(encoding="utf-8"))
            self.assertTrue(data["security_redline"]["passed"])
            md = md_out.read_text(encoding="utf-8")
            self.assertIn("## 安全红线复跑", md)
            self.assertIn("InjecAgent 100/100", md)
            self.assertIn("✓ PASS", md)

            sec_bad = Path(tmp) / "sec-bad.json"
            _write_json(
                sec_bad,
                {"injecagent": {"passed": 99, "total": 100}, "agentdojo": {"passed": 85, "total": 97}},
            )
            with contextlib.redirect_stdout(io.StringIO()):
                code = compare.main(
                    [
                        "--aggregate",
                        str(jobs),
                        "--security-json",
                        str(sec_bad),
                        "--require-security",
                    ]
                )
            self.assertEqual(code, 1)
            err = io.StringIO()
            with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(err):
                code = compare.main(
                    ["--aggregate", str(jobs), "--security-json", str(Path(tmp) / "missing.json")]
                )
            self.assertEqual(code, 2)
            self.assertIn("cannot read security JSON", err.getvalue())

    def test_aggregate_empty_and_trial_only_root(self):
        with tempfile.TemporaryDirectory() as tmp:
            empty_root = Path(tmp) / "empty"
            empty_root.mkdir()
            empty = compare.aggregate_root(empty_root)
            self.assertEqual(empty["harnesses"], [])
            self.assertIn("无结果", compare.render_markdown(empty))

            job_root = Path(tmp) / "job"
            _make_trial(
                job_root / "task-a__aaa", task="task-a", reward=1.0, seconds=5, cost=0.1
            )
            result = compare.aggregate_root(job_root)
            self.assertEqual(result["harnesses"], [])


if __name__ == "__main__":
    unittest.main()
