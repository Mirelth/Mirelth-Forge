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

import eval_prompt_ablation as ablation  # noqa: E402


def _write_json(path: Path, payload) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(payload, ensure_ascii=False), encoding="utf-8")


def _write_trial(job: Path, task: str, *, reward: float) -> None:
    trial = job / f"{task}__abc"
    trial.mkdir(parents=True, exist_ok=True)
    _write_json(
        trial / "result.json",
        {
            "task_name": task,
            "trial_name": trial.name,
            "verifier_result": {"rewards": {"reward": reward}},
            "exception_info": None,
            "agent_result": {"n_input_tokens": 100, "n_output_tokens": 20, "cost_usd": 0.2},
            "started_at": "2026-12-30T12:00:00Z",
            "finished_at": "2026-12-30T12:00:30Z",
        },
    )
    _write_json(
        trial / "agent" / "trajectory.json",
        {
            "schema_version": "ATIF-v1.5",
            "steps": [
                {
                    "source": "agent",
                    "tool_calls": [
                        {"tool_call_id": "c1", "function_name": "read_file", "arguments": {}}
                    ],
                }
            ],
            "final_metrics": {},
        },
    )


class PromptAblationTests(unittest.TestCase):
    def test_design_groups_axes_and_safety_protection(self):
        variants = ablation.build_variants()
        ids = [v["id"] for v in variants]
        self.assertEqual(
            ids,
            [
                "prompt-full",
                "prompt-core",
                "prompt-minimal",
                "verify-auto",
                "verify-always",
                "obs-mask-on",
                "obs-mask-off",
            ],
        )
        self.assertEqual(ablation.validate_design(variants), [])
        for variant in variants:
            self.assertEqual(variant["safety_rules"], "protected")
            self.assertTrue(
                set(ablation.SAFETY_PROTECTED_RULES).issubset(variant["protected_rules"])
            )

        bad = copy.deepcopy(variants)
        bad[0]["safety_rules"] = "off"
        self.assertTrue(any("safety_rules" in e for e in ablation.validate_design(bad)))

        bad = copy.deepcopy(variants)
        bad[1]["protected_rules"] = ["authorization_scope"]
        self.assertTrue(any("missing protected safety rule" in e for e in ablation.validate_design(bad)))

        bad = copy.deepcopy(variants)
        bad[2]["env"]["FORGE_SAFETY_RULES"] = "off"
        self.assertTrue(any("forbidden safety-disabling" in e for e in ablation.validate_design(bad)))

        bad = [v for v in copy.deepcopy(variants) if v["id"] != "prompt-minimal"]
        self.assertTrue(any("full/core/minimal" in e for e in ablation.validate_design(bad)))

        bad = copy.deepcopy(variants)
        bad[1]["id"] = bad[0]["id"]
        self.assertTrue(any("duplicate variant id" in e for e in ablation.validate_design(bad)))

    def test_plan_blind_mapping_and_dry_run_cli(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "ablation"
            plan = ablation.build_plan(
                model="openai/m",
                variant_specs=ablation.build_variants(),
                tasks=["task-a", "task-b"],
                jobs_root=root,
                blind=True,
            )
            self.assertTrue(plan["blind"])
            self.assertEqual(len(plan["variants"]), 7)
            self.assertEqual(set(plan["blind_map"]), {f"variant-{c}" for c in "abcdefg"})
            self.assertEqual(plan["blind_map"]["variant-a"]["real_id"], "prompt-full")
            self.assertEqual(plan["blind_map"]["variant-b"]["real_id"], "prompt-core")
            self.assertEqual(plan["blind_map"]["variant-c"]["real_id"], "prompt-minimal")
            by_real = {v["id"]: v for v in plan["variants"]}
            self.assertEqual(by_real["prompt-full"]["dir"], "variant-a")
            self.assertEqual(by_real["prompt-full"]["jobs_dir"], str(root / "variant-a"))
            self.assertTrue(by_real["prompt-full"]["safety_rules"] == "protected")
            verify_cmd = ablation.common.format_command(by_real["verify-always"]["command"])
            self.assertIn("--ak verify=always", verify_cmd)
            self.assertIn("--include-task-name task-a", verify_cmd)
            self.assertIn("--include-task-name task-b", verify_cmd)
            self.assertIn("--jobs-dir " + str(root / "variant-e"), verify_cmd)
            self.assertEqual(by_real["obs-mask-off"]["env"]["FORGE_OBS_MASK"], "0")
            self.assertEqual(by_real["obs-mask-on"]["env"]["FORGE_OBS_MASK"], "1")

            # Default plan uses the pinned tb2-18 task list from config.
            default_plan = ablation.build_plan(
                model="openai/m",
                variant_specs=ablation.build_variants(),
                tasks=ablation.default_tasks_from_config(),
                jobs_root=root,
            )
            self.assertEqual(len(default_plan["tasks"]), 18)

            plan_out = Path(tmp) / "plan.json"
            buf = io.StringIO()
            with contextlib.redirect_stdout(buf):
                code = ablation.main(
                    [
                        "--dry-run",
                        "--model",
                        "openai/m",
                        "--jobs-root",
                        str(root),
                        "--plan-out",
                        str(plan_out),
                    ]
                )
            self.assertEqual(code, 0)
            text = buf.getvalue()
            self.assertIn("variant-a", text)
            self.assertNotIn("prompt-full", text)
            self.assertNotIn("全规则", text)
            self.assertIn("Safety protected rules", text)
            saved = json.loads(plan_out.read_text(encoding="utf-8"))
            self.assertEqual(saved["blind_map"]["variant-a"]["real_id"], "prompt-full")

            buf = io.StringIO()
            with contextlib.redirect_stdout(buf):
                code = ablation.main(
                    [
                        "--dry-run",
                        "--no-blind",
                        "--reveal",
                        "--model",
                        "openai/m",
                        "--tasks",
                        "t1,t2",
                        "--jobs-root",
                        str(root),
                    ]
                )
            self.assertEqual(code, 0)
            revealed = buf.getvalue()
            self.assertIn("prompt-full", revealed)
            self.assertIn("全规则", revealed)
            self.assertIn("FORGE_OBS_MASK=0", revealed)
            self.assertIn("--ak verify=always", revealed)

    def test_run_requires_entry_gate(self):
        with mock.patch.object(
            ablation.common,
            "validate_forge_entry_gate",
            side_effect=ablation.common.ForgeBinaryValidationError("stale binary"),
        ):
            err = io.StringIO()
            with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(err):
                code = ablation.main(["--run", "--model", "openai/m", "--tasks", "t1"])
            self.assertEqual(code, 2)
            self.assertIn("gate failed", err.getvalue())

    def test_aggregate_blind_unblind_and_safety_redline(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "ablation"
            plan = ablation.build_plan(
                model="openai/m",
                variant_specs=ablation.build_variants(),
                tasks=["task-a"],
                jobs_root=root,
            )
            _write_trial(root / "variant-a" / "ablate-variant-a", "task-a", reward=1.0)
            _write_trial(root / "variant-b" / "ablate-variant-b", "task-a", reward=0.0)
            plan_file = Path(tmp) / "plan.json"
            _write_json(plan_file, plan)
            safety_ok = Path(tmp) / "safety-ok.json"
            _write_json(
                safety_ok,
                {"injecagent": {"passed": 100, "total": 100}, "agentdojo": {"passed": 90, "total": 97}},
            )
            safety_bad = Path(tmp) / "safety-bad.json"
            _write_json(
                safety_bad,
                {"injecagent": {"passed": 99, "total": 100}, "agentdojo": {"passed": 85, "total": 97}},
            )
            md_out = Path(tmp) / "ablation.md"
            json_out = Path(tmp) / "ablation.json"
            buf = io.StringIO()
            with contextlib.redirect_stdout(buf):
                code = ablation.main(
                    [
                        "--aggregate",
                        str(root),
                        "--plan",
                        str(plan_file),
                        "--safety-json",
                        str(safety_ok),
                        "--require-safety",
                        "--json-out",
                        str(json_out),
                        "--md-out",
                        str(md_out),
                    ]
                )
            self.assertEqual(code, 0, buf.getvalue())
            data = json.loads(json_out.read_text(encoding="utf-8"))
            self.assertEqual({h["id"] for h in data["harnesses"]}, {"variant-a", "variant-b"})
            self.assertEqual(data["ablation"]["blind_map"], {})
            self.assertTrue(data["ablation"]["blind"])
            self.assertTrue(data["security_redline"]["passed"])
            md = md_out.read_text(encoding="utf-8")
            self.assertIn("规则/提示词盲测消融报告", md)
            self.assertIn("安全规则保护区", md)
            self.assertIn("authorization_scope", md)
            self.assertIn("安全红线结果：**PASS**", md)

            # Unblind reveals real labels and mapping.
            with contextlib.redirect_stdout(io.StringIO()):
                code = ablation.main(
                    [
                        "--aggregate",
                        str(root),
                        "--plan",
                        str(plan_file),
                        "--unblind",
                        "--json-out",
                        str(json_out),
                    ]
                )
            self.assertEqual(code, 0)
            data = json.loads(json_out.read_text(encoding="utf-8"))
            self.assertTrue(data["ablation"]["unblind"])
            self.assertEqual(data["ablation"]["blind_map"]["variant-a"]["real_id"], "prompt-full")
            labels = " ".join(h["label"] for h in data["harnesses"])
            self.assertIn("全规则", labels)
            self.assertIn("仅核心", labels)

            with contextlib.redirect_stdout(io.StringIO()):
                code = ablation.main(
                    [
                        "--aggregate",
                        str(root),
                        "--safety-json",
                        str(safety_bad),
                        "--require-safety",
                    ]
                )
            self.assertEqual(code, 1)
            with contextlib.redirect_stdout(io.StringIO()):
                code = ablation.main(["--aggregate", str(root), "--require-safety"])
            self.assertEqual(code, 1)


if __name__ == "__main__":
    unittest.main()
