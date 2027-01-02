import asyncio
import json
import tempfile
import unittest
from datetime import datetime
from pathlib import Path
from types import SimpleNamespace

from eval.harbor import forge_agent
from eval.harbor.forge_agent import (
    ForgeAgent,
    ForgeBinaryValidationError,
    find_latest_forge_session,
    forge_session_to_atif,
    load_forge_session,
    normalize_container_arch,
    parse_go_build_info,
    parse_forge_version,
    parse_task_agent_timeout,
    read_forge_build_info,
    resolve_base_url,
    resolve_provider_and_model,
    resolve_task_agent_timeout,
    resolve_turn_time_budget_sec,
    rewrite_localhost_url,
    validate_forge_binary_identity,
    validate_forge_version_output,
    write_trajectory,
)

try:
    from harbor.models.agent.context import AgentContext
except ImportError:  # offline test environments without harbor

    class AgentContext:  # type: ignore[no-redef]
        def __init__(self):
            self.n_input_tokens = None
            self.n_output_tokens = None
            self.n_cache_tokens = None
            self.cost_usd = None


def _write(path: Path, payload) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    if isinstance(payload, str):
        path.write_text(payload, encoding="utf-8")
    else:
        path.write_text(json.dumps(payload), encoding="utf-8")


def _sample_tree() -> dict:
    return {
        "id": "sess-1",
        "title": "fix bug",
        "cwd": "/app",
        "currentBranch": "main",
        "headId": "n3",
        "branches": {"main": "n3"},
        "order": ["n1", "n2", "n3"],
        "usageInput": 111,
        "usageOutput": 22,
        "costUsd": 0.001,
        "nodes": {
            "n1": {
                "id": "n1",
                "role": "user",
                "content": "please fix it",
                "createdAt": 1700000000000,
            },
            "n2": {
                "id": "n2",
                "parentId": "n1",
                "role": "assistant",
                "content": "reading files",
                "reasoning": "think first",
                "createdAt": 1700000005000,
                "toolCalls": [
                    {"id": "call-1", "name": "read_file", "arguments": '{"path": "a.go"}'},
                ],
                "toolResults": [{"tool_call_id": "call-1", "content": "package a"}],
            },
            "n3": {
                "id": "n3",
                "parentId": "n2",
                "role": "assistant",
                "content": "done",
                "createdAt": 1700000010000,
            },
        },
    }


class ForgeAgentUnitTests(unittest.TestCase):
    def test_resolve_provider_and_model_gateway(self):
        provider, model = resolve_provider_and_model(
            "openai/openkodo/deepseek-v4.1-flash-1017",
            env={},
        )
        self.assertEqual(provider, "openai")
        self.assertEqual(model, "openkodo/deepseek-v4.1-flash-1017")

    def test_resolve_provider_and_model_openrouter_preserves_prefix(self):
        provider, model = resolve_provider_and_model(
            "openrouter/anthropic/claude-sonnet-4",
            explicit_provider="openrouter",
            env={},
        )
        self.assertEqual(provider, "openrouter")
        self.assertEqual(model, "openrouter/anthropic/claude-sonnet-4")

    def test_rewrite_localhost_url(self):
        self.assertEqual(
            rewrite_localhost_url("http://127.0.0.1:3425/v1"),
            "http://host.docker.internal:3425/v1",
        )
        self.assertEqual(
            rewrite_localhost_url("http://localhost:8080/v1"),
            "http://host.docker.internal:8080/v1",
        )
        self.assertEqual(
            rewrite_localhost_url("http://127.0.0.1:3425/v1", rewrite_localhost=False),
            "http://127.0.0.1:3425/v1",
        )
        self.assertEqual(
            rewrite_localhost_url("https://api.openai.com/v1"),
            "https://api.openai.com/v1",
        )

    def test_resolve_base_url_prefers_explicit_and_rewrites(self):
        url = resolve_base_url(
            "openai",
            env={"OPENAI_BASE_URL": "http://127.0.0.1:3425/v1"},
        )
        self.assertEqual(url, "http://host.docker.internal:3425/v1")

    def test_cli_flags_and_kwarg_coercion(self):
        with tempfile.TemporaryDirectory() as tmp:
            agent = ForgeAgent(
                logs_dir=Path(tmp),
                model_name="openai/gpt-4o-mini",
                max_turns="48",
                thinking="high",
                run_code="true",
                defer_tools="1",
            )
            args = agent.build_cli_args()
            self.assertIn("--max-turns", args)
            self.assertIn("48", args)
            self.assertIn("--thinking", args)
            self.assertIn("high", args)
            self.assertIn("--run-code", args)
            self.assertIn("--defer-tools", args)

            env = agent.build_container_env(
                host_env={
                    "OPENAI_API_KEY": "sk-test",
                    "OPENAI_BASE_URL": "http://127.0.0.1:3425/v1",
                }
            )
            self.assertEqual(env["FORGE_PROVIDER"], "openai")
            self.assertEqual(env["FORGE_MODEL"], "gpt-4o-mini")
            self.assertEqual(env["FORGE_BASE_URL"], "http://host.docker.internal:3425/v1")
            self.assertEqual(env["OPENAI_API_KEY"], "sk-test")
            self.assertEqual(env["FORGE_USAGE_JSON"], "/logs/agent/forge-usage.json")

    def test_default_max_turns_and_sandbox_env(self):
        with tempfile.TemporaryDirectory() as tmp:
            agent = ForgeAgent(logs_dir=Path(tmp))
            args = agent.build_cli_args()
            self.assertEqual(args[args.index("--max-turns") + 1], "128")
            self.assertEqual(args[args.index("--tool-profile") + 1], "headless")
            env = agent.build_container_env(host_env={})
            self.assertEqual(env["FORGE_SANDBOX"], "0")

            sandboxed = ForgeAgent(logs_dir=Path(tmp), sandbox="true")
            env = sandboxed.build_container_env(host_env={})
            self.assertEqual(env["FORGE_SANDBOX"], "1")
            self.assertEqual(
                sandboxed.build_forge_config(),
                {"sandbox": True, "sandboxNetwork": True},
            )

    def test_turn_time_budget_derived_from_agent_timeout(self):
        import os
        from unittest import mock

        self.assertEqual(resolve_turn_time_budget_sec(900), 810)
        self.assertEqual(resolve_turn_time_budget_sec("900"), 810)
        self.assertEqual(resolve_turn_time_budget_sec(1800.0), 1620)
        # The watermark must never exceed the Harbor deadline for short timeouts.
        self.assertEqual(resolve_turn_time_budget_sec(30), 27)
        self.assertEqual(resolve_turn_time_budget_sec(60), 54)
        self.assertEqual(resolve_turn_time_budget_sec(66), 60)
        self.assertIsNone(resolve_turn_time_budget_sec(None))
        self.assertIsNone(resolve_turn_time_budget_sec(""))
        self.assertIsNone(resolve_turn_time_budget_sec(0))
        with self.assertRaises(ValueError):
            resolve_turn_time_budget_sec("not-a-number")

        with tempfile.TemporaryDirectory() as tmp:
            with mock.patch.dict(os.environ, {}, clear=False):
                os.environ.pop("FORGE_AGENT_TIMEOUT_SEC", None)
                default_agent = ForgeAgent(logs_dir=Path(tmp))
                self.assertNotIn(
                    "FORGE_TURN_TIME_BUDGET_SEC",
                    default_agent.build_container_env(host_env={}),
                )

                agent = ForgeAgent(logs_dir=Path(tmp), agent_timeout_sec=900)
                env = agent.build_container_env(host_env={})
                self.assertEqual(env["FORGE_TURN_TIME_BUDGET_SEC"], "810")

                floored = ForgeAgent(logs_dir=Path(tmp), agent_timeout_sec="30")
                self.assertEqual(
                    floored.build_container_env(host_env={})[
                        "FORGE_TURN_TIME_BUDGET_SEC"
                    ],
                    "27",
                )

            with mock.patch.dict(os.environ, {"FORGE_AGENT_TIMEOUT_SEC": "1800"}):
                from_env = ForgeAgent(logs_dir=Path(tmp))
                self.assertEqual(
                    from_env.build_container_env(host_env={})[
                        "FORGE_TURN_TIME_BUDGET_SEC"
                    ],
                    "1620",
                )
                override = ForgeAgent(logs_dir=Path(tmp), agent_timeout_sec=600)
                self.assertEqual(
                    override.build_container_env(host_env={})[
                        "FORGE_TURN_TIME_BUDGET_SEC"
                    ],
                    "540",
                )

        with tempfile.TemporaryDirectory() as tmp:
            with mock.patch.dict(os.environ, {"FORGE_AGENT_TIMEOUT_SEC": "junk"}):
                with self.assertRaises(ValueError):
                    ForgeAgent(logs_dir=Path(tmp))

    def test_task_timeout_preferred_over_agent_timeout(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            task_dir = root / "task"
            env_dir = task_dir / "environment"
            env_dir.mkdir(parents=True)
            (task_dir / "task.toml").write_text(
                "[agent]\ntimeout_sec = 900.0\n\n[verifier]\ntimeout_sec = 300.0\n",
                encoding="utf-8",
            )
            trial_dir = root / "trial"
            trial_dir.mkdir()
            (trial_dir / "config.json").write_text(
                json.dumps(
                    {"agent_timeout_multiplier": 1.5, "timeout_multiplier": 1.0}
                ),
                encoding="utf-8",
            )

            class _Env:
                environment_dir = env_dir
                trial_paths = SimpleNamespace(trial_dir=trial_dir)

            self.assertEqual(parse_task_agent_timeout(task_dir), 900.0)
            self.assertEqual(resolve_task_agent_timeout(_Env()), 1350.0)

            agent = ForgeAgent(logs_dir=root / "logs", agent_timeout_sec=120)
            env = agent.build_container_env(host_env={}, environment=_Env())
            self.assertEqual(env["FORGE_TURN_TIME_BUDGET_SEC"], "1215")
            # Without Harbor task metadata, fall back to --agent-timeout-sec.
            fallback = agent.build_container_env(host_env={})
            self.assertEqual(fallback["FORGE_TURN_TIME_BUDGET_SEC"], "108")

            (trial_dir / "config.json").write_text(
                json.dumps(
                    {"agent": {"override_timeout_sec": 600}, "timeout_multiplier": 1.0}
                ),
                encoding="utf-8",
            )
            override = agent.build_container_env(host_env={}, environment=_Env())
            self.assertEqual(override["FORGE_TURN_TIME_BUDGET_SEC"], "540")

            legacy = root / "legacy-task"
            legacy.mkdir()
            (legacy / "task.yaml").write_text(
                "max_agent_timeout_sec: 1200.0\nmax_test_timeout_sec: 300.0\n",
                encoding="utf-8",
            )
            self.assertEqual(parse_task_agent_timeout(legacy), 1200.0)

    def test_read_forge_build_info_offline_without_go(self):
        def _uvarint(value: int) -> bytes:
            out = bytearray()
            while True:
                byte = value & 0x7F
                value >>= 7
                if value:
                    out.append(byte | 0x80)
                else:
                    out.append(byte)
                    return bytes(out)

        version = b"go1.26.10"
        modinfo = (
            "path\tx\nmod\tx\t(devel)\t\n"
            f"build\tvcs.revision={'a' * 40}\n"
            "build\tvcs.modified=false\n"
            "build\tGOOS=linux\n"
        ).encode("utf-8")
        blob = (
            b"PAD" * 64
            + b"\xff Go buildinf:"
            + bytes([8, 2])
            + b"\x00" * 16
            + _uvarint(len(version))
            + version
            + _uvarint(len(modinfo))
            + modinfo
            + b"TAIL"
        )
        with tempfile.TemporaryDirectory() as tmp:
            from unittest import mock

            binary = Path(tmp) / "forge-linux-amd64"
            binary.write_bytes(blob)
            with mock.patch.object(forge_agent.shutil, "which", return_value=None):
                settings = read_forge_build_info(binary)
            self.assertEqual(settings["vcs.revision"], "a" * 40)
            self.assertEqual(settings["vcs.modified"], "false")
            self.assertEqual(settings["GOOS"], "linux")

            empty = Path(tmp) / "no-buildinfo"
            empty.write_bytes(b"not a go binary")
            with mock.patch.object(forge_agent.shutil, "which", return_value=None):
                with self.assertRaises(ForgeBinaryValidationError):
                    read_forge_build_info(empty)

    def test_tool_profile_default_and_override(self):
        with tempfile.TemporaryDirectory() as tmp:
            default_agent = ForgeAgent(logs_dir=Path(tmp))
            self.assertEqual(default_agent._tool_profile, "headless")
            self.assertEqual(
                default_agent.build_cli_args()[
                    default_agent.build_cli_args().index("--tool-profile") + 1
                ],
                "headless",
            )

            full_agent = ForgeAgent(logs_dir=Path(tmp), tool_profile="Full")
            self.assertEqual(full_agent._tool_profile, "full")
            args = full_agent.build_cli_args()
            self.assertEqual(args[args.index("--tool-profile") + 1], "full")

            empty_agent = ForgeAgent(logs_dir=Path(tmp), tool_profile="")
            self.assertEqual(empty_agent._tool_profile, "headless")

            with self.assertRaises(ValueError):
                ForgeAgent(logs_dir=Path(tmp), tool_profile="bogus")

    def test_populate_context_post_run(self):
        with tempfile.TemporaryDirectory() as tmp:
            logs_dir = Path(tmp)
            (logs_dir / "forge-usage.json").write_text(
                json.dumps(
                    {
                        "input_tokens": 1200,
                        "output_tokens": 340,
                        "cache_read_tokens": 500,
                        "cache_creation_tokens": 100,
                        "cost_usd": 0.0123,
                    }
                ),
                encoding="utf-8",
            )
            agent = ForgeAgent(logs_dir=logs_dir)
            ctx = AgentContext()
            agent.populate_context_post_run(ctx)
            self.assertEqual(ctx.n_input_tokens, 1200)
            self.assertEqual(ctx.n_output_tokens, 340)
            self.assertEqual(ctx.n_cache_tokens, 600)
            self.assertAlmostEqual(ctx.cost_usd, 0.0123)

    def test_normalize_container_arch(self):
        self.assertEqual(normalize_container_arch("x86_64\n"), "amd64")
        self.assertEqual(normalize_container_arch("aarch64"), "arm64")

    def test_forge_config_disables_sandbox_by_default(self):
        with tempfile.TemporaryDirectory() as tmp:
            default_agent = ForgeAgent(logs_dir=Path(tmp))
            self.assertEqual(
                default_agent.build_forge_config(),
                {"sandbox": False, "sandboxNetwork": True},
            )
            override_agent = ForgeAgent(
                logs_dir=Path(tmp),
                sandbox="true",
                sandbox_network="false",
            )
            self.assertEqual(
                override_agent.build_forge_config(),
                {"sandbox": True, "sandboxNetwork": False},
            )

    def test_parse_forge_version(self):
        self.assertEqual(parse_forge_version("forge v1.0.0\n"), "v1.0.0")
        self.assertEqual(parse_forge_version("Forge 1.1.2-dev.1 (linux/amd64)"), "1.1.2-dev.1")
        self.assertEqual(parse_forge_version(""), "unknown")
        self.assertEqual(parse_forge_version("dev build"), "dev build")

    def test_strict_version_and_build_info_gate(self):
        self.assertEqual(
            validate_forge_version_output("forge 1.1.0 (Powered by synth)\n", "v1.1.0"),
            "1.1.0",
        )
        with self.assertRaises(ForgeBinaryValidationError):
            validate_forge_version_output("forge 1.0.0 (Powered by synth)\n", "1.1.0")
        with self.assertRaises(ForgeBinaryValidationError):
            validate_forge_version_output("dev build\n")

        settings = parse_go_build_info(
            "forge-linux-amd64: go1.27.4\n"
            "\tpath\tgithub.com/Mirelth/Mirelth-Forge/cmd/forge\n"
            "\tbuild\tGOOS=linux\n"
            "\tbuild\tGOARCH=amd64\n"
            "\tbuild\tvcs.revision=" + "a" * 40 + "\n"
            "\tbuild\tvcs.modified=false\n"
        )
        self.assertEqual(settings["vcs.revision"], "a" * 40)
        self.assertEqual(settings["GOARCH"], "amd64")

        with tempfile.TemporaryDirectory() as tmp:
            binary = Path(tmp) / "forge-linux-amd64"
            binary.write_bytes(b"fake")
            identity = validate_forge_binary_identity(
                binary,
                expected_version="1.1.0",
                expected_commit="a" * 12,
                build_info_reader=lambda _path: settings,
            )
            self.assertEqual(identity["revision_short"], "a" * 12)

            with self.assertRaises(ForgeBinaryValidationError):
                validate_forge_binary_identity(
                    binary,
                    expected_commit="b" * 40,
                    build_info_reader=lambda _path: settings,
                )

            dirty = dict(settings, **{"vcs.modified": "true"})
            with self.assertRaises(ForgeBinaryValidationError):
                validate_forge_binary_identity(
                    binary,
                    expected_commit="a" * 40,
                    build_info_reader=lambda _path: dirty,
                )

    def test_resolve_local_binary_honors_forge_linux_bin_and_binary_path(self):
        import os
        from unittest import mock

        with tempfile.TemporaryDirectory() as tmp:
            env_bin = Path(tmp) / "env-forge-linux"
            env_bin.write_bytes(b"env")
            explicit = Path(tmp) / "explicit-forge-linux"
            explicit.write_bytes(b"explicit")

            with mock.patch.dict(os.environ, {"FORGE_LINUX_BIN": str(env_bin)}):
                agent = ForgeAgent(logs_dir=Path(tmp))
                self.assertEqual(agent._resolve_local_binary("amd64"), env_bin)

                explicit_agent = ForgeAgent(
                    logs_dir=Path(tmp), binary_path=str(explicit)
                )
                self.assertEqual(
                    explicit_agent._resolve_local_binary("amd64"), explicit
                )

    def test_build_container_env_forwards_shell_persist(self):
        with tempfile.TemporaryDirectory() as tmp:
            agent = ForgeAgent(logs_dir=Path(tmp))
            env = agent.build_container_env(host_env={"FORGE_SHELL_PERSIST": "1"})
            self.assertEqual(env["FORGE_SHELL_PERSIST"], "1")
            default_env = agent.build_container_env(host_env={})
            self.assertNotIn("FORGE_SHELL_PERSIST", default_env)

    def test_build_container_env_forwards_ablation_switches(self):
        with tempfile.TemporaryDirectory() as tmp:
            agent = ForgeAgent(logs_dir=Path(tmp))
            switches = {
                "FORGE_OBS_MASK": "0",
                "FORGE_DUP_GUARD": "all",
                "FORGE_NATIVE_LOOP": "1",
                "FORGE_REASONING_STRATEGY": "interleaved",
                "FORGE_PROMPT_PROFILE": "minimal",
            }
            env = agent.build_container_env(host_env=dict(switches))
            for key, value in switches.items():
                self.assertEqual(env.get(key), value)
            default_env = agent.build_container_env(host_env={})
            for key in switches:
                self.assertNotIn(key, default_env)

    def test_verify_default_env_forwarding_and_validation(self):
        import os
        from unittest import mock

        with tempfile.TemporaryDirectory() as tmp:
            with mock.patch.dict(os.environ, {}, clear=False):
                os.environ.pop("FORGE_VERIFY", None)

                default_agent = ForgeAgent(logs_dir=Path(tmp))
                self.assertIsNone(default_agent._verify)
                self.assertNotIn(
                    "FORGE_VERIFY", default_agent.build_container_env(host_env={})
                )

                for mode in ("off", "auto", "always"):
                    agent = ForgeAgent(logs_dir=Path(tmp), verify=mode)
                    env = agent.build_container_env(host_env={})
                    self.assertEqual(env["FORGE_VERIFY"], mode)

                normalized = ForgeAgent(logs_dir=Path(tmp), verify=" ALWAYS ")
                self.assertEqual(normalized._verify, "always")
                self.assertEqual(
                    normalized.build_container_env(host_env={})["FORGE_VERIFY"],
                    "always",
                )

                forwarded = ForgeAgent(logs_dir=Path(tmp))
                env = forwarded.build_container_env(
                    host_env={"FORGE_VERIFY": "off"}
                )
                self.assertEqual(env["FORGE_VERIFY"], "off")

                override = ForgeAgent(logs_dir=Path(tmp), verify="always")
                env = override.build_container_env(
                    host_env={"FORGE_VERIFY": "off"}
                )
                self.assertEqual(env["FORGE_VERIFY"], "always")

                self.assertIsNone(ForgeAgent(logs_dir=Path(tmp), verify="")._verify)
                self.assertNotIn(
                    "FORGE_VERIFY",
                    forwarded.build_container_env(host_env={"FORGE_VERIFY": ""}),
                )

                with self.assertRaises(ValueError):
                    ForgeAgent(logs_dir=Path(tmp), verify="bogus")
                with self.assertRaises(ValueError):
                    ForgeAgent(logs_dir=Path(tmp)).build_container_env(
                        host_env={"FORGE_VERIFY": "sometimes"}
                    )

            with mock.patch.dict(os.environ, {"FORGE_VERIFY": "off"}):
                self.assertEqual(
                    ForgeAgent(logs_dir=Path(tmp)).build_container_env(
                        host_env={}
                    )["FORGE_VERIFY"],
                    "off",
                )
            with mock.patch.dict(os.environ, {"FORGE_VERIFY": "bogus"}):
                with self.assertRaises(ValueError):
                    ForgeAgent(logs_dir=Path(tmp))

    def test_allow_dirty_binary_defaults_to_env_and_explicit_kwarg_overrides(self):
        import os
        from unittest import mock

        with tempfile.TemporaryDirectory() as tmp:
            with mock.patch.dict(os.environ, {"FORGE_ALLOW_DIRTY_BINARY": "1"}):
                self.assertTrue(
                    ForgeAgent(logs_dir=Path(tmp))._allow_dirty_binary
                )
                self.assertFalse(
                    ForgeAgent(
                        logs_dir=Path(tmp), allow_dirty_binary="false"
                    )._allow_dirty_binary
                )
                self.assertFalse(
                    ForgeAgent(
                        logs_dir=Path(tmp), allow_dirty_binary=False
                    )._allow_dirty_binary
                )
            with mock.patch.dict(os.environ, {}, clear=False):
                os.environ.pop("FORGE_ALLOW_DIRTY_BINARY", None)
                self.assertFalse(
                    ForgeAgent(logs_dir=Path(tmp))._allow_dirty_binary
                )
                self.assertTrue(
                    ForgeAgent(
                        logs_dir=Path(tmp), allow_dirty_binary="true"
                    )._allow_dirty_binary
                )


class ForgeSessionToATIFTests(unittest.TestCase):
    def test_converts_tree_to_atif(self):
        usage = {
            "input_tokens": 1500,
            "output_tokens": 320,
            "cache_read_tokens": 400,
            "cache_creation_tokens": 50,
            "cost_usd": 0.0123,
        }
        trajectory = forge_session_to_atif(
            _sample_tree(),
            usage,
            model_name="openai/gpt-4o-mini",
            agent_version="v1.0.0",
        )
        self.assertIsNotNone(trajectory)
        self.assertEqual(trajectory["schema_version"], "ATIF-v1.5")
        self.assertEqual(trajectory["agent"]["name"], "forge")
        self.assertEqual(trajectory["agent"]["version"], "v1.0.0")
        self.assertEqual(trajectory["agent"]["model_name"], "openai/gpt-4o-mini")

        steps = trajectory["steps"]
        self.assertEqual([s["step_id"] for s in steps], [1, 2, 3])
        self.assertEqual([s["source"] for s in steps], ["user", "agent", "agent"])
        self.assertEqual(steps[0]["message"], "please fix it")
        self.assertNotIn("model_name", steps[0])
        self.assertNotIn("tool_calls", steps[0])
        for step in steps:
            datetime.fromisoformat(step["timestamp"].replace("Z", "+00:00"))

        self.assertEqual(steps[1]["reasoning_content"], "think first")
        self.assertEqual(
            steps[1]["tool_calls"],
            [
                {
                    "tool_call_id": "call-1",
                    "function_name": "read_file",
                    "arguments": {"path": "a.go"},
                }
            ],
        )
        self.assertEqual(
            steps[1]["observation"]["results"],
            [{"source_call_id": "call-1", "content": "package a"}],
        )

        last_metrics = steps[-1]["metrics"]
        self.assertEqual(last_metrics["prompt_tokens"], 1500)
        self.assertEqual(last_metrics["completion_tokens"], 320)
        self.assertEqual(last_metrics["cached_tokens"], 400)
        self.assertAlmostEqual(last_metrics["cost_usd"], 0.0123)

        final = trajectory["final_metrics"]
        self.assertEqual(final["total_steps"], 3)
        self.assertEqual(final["total_prompt_tokens"], 1500)
        self.assertEqual(final["total_completion_tokens"], 320)
        self.assertEqual(final["total_cached_tokens"], 400)
        self.assertAlmostEqual(final["total_cost_usd"], 0.0123)
        self.assertEqual(final["extra"], {"cache_creation_tokens": 50})

    def test_usage_fallback_to_session_totals(self):
        trajectory = forge_session_to_atif(_sample_tree())
        final = trajectory["final_metrics"]
        self.assertEqual(final["total_prompt_tokens"], 111)
        self.assertEqual(final["total_completion_tokens"], 22)
        self.assertAlmostEqual(final["total_cost_usd"], 0.001)

    def test_tool_role_nodes_attach_to_previous_agent_step(self):
        tree = _sample_tree()
        tree["nodes"]["n2"].pop("toolResults", None)
        tree["nodes"]["n2b"] = {
            "id": "n2b",
            "parentId": "n2",
            "role": "tool",
            "content": "tool output",
            "toolCallId": "call-1",
            "createdAt": 1700000007000,
        }
        tree["headId"] = "n3"
        tree["nodes"]["n3"]["parentId"] = "n2b"
        trajectory = forge_session_to_atif(tree)
        steps = trajectory["steps"]
        self.assertEqual(len(steps), 3)
        self.assertEqual(
            steps[1]["observation"]["results"],
            [{"source_call_id": "call-1", "content": "tool output"}],
        )

    def test_structured_tool_trace_usage_and_model_metadata(self):
        tree = {
            "id": "sess-h0-18",
            "headId": "a1",
            "nodes": {
                "u1": {"id": "u1", "role": "user", "content": "fix it"},
                "a1": {
                    "id": "a1",
                    "parentId": "u1",
                    "role": "assistant",
                    "content": "reading",
                    "model": "openai/gpt-4o-mini",
                    "modelParams": {"temperature": 0.2, "max_tokens": 4096},
                    "toolCalls": [
                        {
                            "id": "call-1",
                            "name": "read_file",
                            "arguments": '{"path":"a.go"}',
                            "startedAt": 1700000005000,
                        }
                    ],
                    "toolResults": [
                        {
                            "call_id": "call-1",
                            "name": "read_file",
                            "content": "package a",
                            "outputRef": "out-42",
                            "truncated": True,
                            "isError": False,
                            "durationMs": 17,
                        },
                        {
                            "call_id": "call-1",
                            "name": "bash",
                            "content": "",
                            "outputRef": "out-43",
                            "isError": True,
                            "errorCode": "E_TIMEOUT",
                            "durationMs": 900,
                        },
                    ],
                    "usage": {
                        "inputTokens": 120,
                        "outputTokens": 30,
                        "cacheReadTokens": 40,
                        "cacheCreationTokens": 10,
                        "costUsd": 0.002,
                    },
                },
            },
        }
        trajectory = forge_session_to_atif(tree)
        step = trajectory["steps"][1]
        self.assertEqual(
            step["tool_calls"],
            [
                {
                    "tool_call_id": "call-1",
                    "function_name": "read_file",
                    "arguments": {"path": "a.go"},
                }
            ],
        )
        self.assertEqual(step["model_name"], "openai/gpt-4o-mini")
        self.assertEqual(step["extra"], {"model_params": {"temperature": 0.2, "max_tokens": 4096}})
        self.assertEqual(step["metrics"]["prompt_tokens"], 120)
        self.assertEqual(step["metrics"]["completion_tokens"], 30)
        self.assertEqual(step["metrics"]["cached_tokens"], 40)
        self.assertEqual(step["metrics"]["cost_usd"], 0.002)
        self.assertEqual(step["metrics"]["extra"], {"cache_creation_tokens": 10})
        results = step["observation"]["results"]
        self.assertEqual(results[0]["source_call_id"], "call-1")
        self.assertEqual(results[0]["content"], "package a")
        self.assertEqual(
            results[0]["extra"],
            {"output_ref": "out-42", "truncated": True, "duration_ms": 17},
        )
        self.assertEqual(results[1]["content"], "[output stored: out-43]")
        self.assertEqual(
            results[1]["extra"],
            {
                "output_ref": "out-43",
                "is_error": True,
                "error_code": "E_TIMEOUT",
                "duration_ms": 900,
            },
        )
        # Node usage is summed into final_metrics when session totals are absent.
        final = trajectory["final_metrics"]
        self.assertEqual(final["total_prompt_tokens"], 120)
        self.assertEqual(final["total_completion_tokens"], 30)
        self.assertEqual(final["total_cached_tokens"], 40)
        self.assertEqual(final["extra"], {"cache_creation_tokens": 10})
        self.assertAlmostEqual(final["total_cost_usd"], 0.002)

    def test_per_step_usage_is_not_double_counted_with_aggregate(self):
        tree = {
            "id": "sess-usage",
            "headId": "a2",
            "nodes": {
                "u1": {"id": "u1", "role": "user", "content": "fix it"},
                "a1": {
                    "id": "a1",
                    "parentId": "u1",
                    "role": "assistant",
                    "content": "step one",
                    "usage": {"inputTokens": 100, "outputTokens": 10, "costUsd": 0.001},
                },
                "a2": {
                    "id": "a2",
                    "parentId": "a1",
                    "role": "assistant",
                    "content": "step two",
                    "usage": {"inputTokens": 50, "outputTokens": 5, "costUsd": 0.0005},
                },
            },
        }
        trajectory = forge_session_to_atif(tree)
        steps = [s for s in trajectory["steps"] if s["source"] == "agent"]
        self.assertEqual(steps[0]["metrics"]["prompt_tokens"], 100)
        self.assertEqual(steps[1]["metrics"]["prompt_tokens"], 50)
        self.assertEqual(steps[1]["metrics"]["completion_tokens"], 5)
        self.assertAlmostEqual(steps[1]["metrics"]["cost_usd"], 0.0005)
        final = trajectory["final_metrics"]
        self.assertEqual(final["total_prompt_tokens"], 150)
        self.assertEqual(final["total_completion_tokens"], 15)
        self.assertAlmostEqual(final["total_cost_usd"], 0.0015)

    def test_missing_tool_calls_are_not_fabricated_from_logs(self):
        tree = _sample_tree()
        for key in ("toolCalls", "toolResults"):
            tree["nodes"]["n2"].pop(key, None)
        trajectory = forge_session_to_atif(tree)
        self.assertIsNone(trajectory["steps"][1].get("tool_calls"))
        self.assertNotIn("notes", trajectory)

    def test_empty_session_returns_none(self):
        self.assertIsNone(forge_session_to_atif(None))
        self.assertIsNone(forge_session_to_atif({}))
        self.assertIsNone(forge_session_to_atif({"id": "x", "nodes": {}}))

    def test_chain_follows_parent_links_and_branches(self):
        tree = _sample_tree()
        tree["nodes"]["n4"] = {
            "id": "n4",
            "parentId": "n3",
            "role": "user",
            "content": "follow up",
            "createdAt": 1700000020000,
        }
        tree["branches"]["feature"] = "n4"
        tree["currentBranch"] = "feature"
        tree["headId"] = ""
        trajectory = forge_session_to_atif(tree)
        self.assertEqual([s["message"] for s in trajectory["steps"]], [
            "please fix it",
            "reading files",
            "done",
            "follow up",
        ])

    def test_events_log_reconstruction_and_loading(self):
        with tempfile.TemporaryDirectory() as tmp:
            session_dir = Path(tmp) / "sessions" / "abc"
            session_dir.mkdir(parents=True)
            _write(
                session_dir / "snapshot.json",
                {
                    "format": 2,
                    "seq": 2,
                    "tree": {
                        "id": "abc",
                        "title": "t",
                        "currentBranch": "main",
                        "branches": {},
                        "nodes": {},
                        "order": [],
                    },
                },
            )
            events = [
                {"seq": 1, "type": "init", "data": {"id": "abc", "createdAt": 1700000000000}},
                {
                    "seq": 2,
                    "type": "node",
                    "data": {"id": "u1", "role": "user", "content": "hi", "createdAt": 1700000000000},
                },
                {
                    "seq": 3,
                    "type": "node",
                    "data": {
                        "id": "a1",
                        "parentId": "u1",
                        "role": "assistant",
                        "content": "hello",
                        "createdAt": 1700000001000,
                    },
                },
                {"seq": 4, "type": "head", "data": {"head": "a1", "currentBranch": "main"}},
                {"seq": 5, "type": "usage", "data": {"input": 10, "output": 5, "costUsd": 0.0001}},
            ]
            _write(
                session_dir / "events.jsonl",
                "\n".join(json.dumps(e) for e in events) + "\n{torn line",
            )
            loaded = load_forge_session(session_dir)
            self.assertEqual(loaded["headId"], "a1")
            self.assertEqual(loaded["usageInput"], 10)
            trajectory = forge_session_to_atif(loaded)
            self.assertEqual([s["message"] for s in trajectory["steps"]], ["hi", "hello"])
            self.assertEqual(trajectory["final_metrics"]["total_prompt_tokens"], 10)
            self.assertEqual(trajectory["final_metrics"]["total_completion_tokens"], 5)

    def test_legacy_json_session_loading_and_find_latest(self):
        with tempfile.TemporaryDirectory() as tmp:
            home = Path(tmp)
            sessions = home / "sessions"
            _write(sessions / "old.json", _sample_tree())
            newer_dir = sessions / "newer"
            newer_dir.mkdir(parents=True)
            _write(
                newer_dir / "snapshot.json",
                {
                    "id": "newer",
                    "nodes": {"n1": {"id": "n1", "role": "user", "content": "newest"}},
                    "headId": "n1",
                },
            )
            legacy_dir = sessions / "older"
            legacy_dir.mkdir(parents=True)
            _write(
                legacy_dir / "snapshot.json",
                {
                    "id": "older",
                    "nodes": {"n1": {"id": "n1", "role": "user", "content": "older"}},
                    "headId": "n1",
                },
            )
            # Ensure deterministic mtimes independent of creation order.
            import os

            os.utime(legacy_dir / "snapshot.json", (1000, 1000))
            os.utime(sessions / "old.json", (1500, 1500))
            os.utime(newer_dir / "snapshot.json", (2000, 2000))

            latest = find_latest_forge_session(home)
            self.assertEqual(latest, newer_dir)
            self.assertEqual(load_forge_session(sessions / "old.json")["id"], "sess-1")

    def test_write_trajectory_is_atomic_json(self):
        with tempfile.TemporaryDirectory() as tmp:
            target = Path(tmp) / "trajectory.json"
            write_trajectory(target, forge_session_to_atif(_sample_tree()))
            payload = json.loads(target.read_text(encoding="utf-8"))
            self.assertEqual(payload["steps"][0]["source"], "user")
            self.assertFalse(target.with_name("trajectory.json.tmp").exists())


class _FakeExecResult:
    def __init__(self, return_code: int = 0, stdout: str = "", stderr: str = ""):
        self.return_code = return_code
        self.stdout = stdout
        self.stderr = stderr


class _FakeEnvironment:
    """Environment double compatible with both stub and real Harbor agents.

    The offline stub calls ``environment.exec_as_agent``; real Harbor's
    ``BaseInstalledAgent.exec_as_agent`` routes through ``_exec`` and calls
    ``environment.exec`` expecting ``return_code``/``stdout``/``stderr``.
    """

    def __init__(self, remote_home: Path | None):
        self.remote_home = remote_home
        self.commands: list[str] = []
        self.uploads: list[tuple[str, str]] = []

    async def exec(self, command, cwd=None, env=None, timeout_sec=None, user=None):
        self.commands.append(command)
        return _FakeExecResult()

    async def exec_as_agent(self, command, **kwargs):
        return await self.exec(command, **kwargs)

    async def upload_file(self, source_path, target_path):
        self.uploads.append((str(source_path), str(target_path)))

    async def download_dir(self, source_dir: str, target_dir: Path) -> None:
        if self.remote_home is None:
            raise RuntimeError("download failed")
        import shutil

        shutil.copytree(self.remote_home, Path(target_dir), dirs_exist_ok=True)


class ForgeAgentExportTests(unittest.IsolatedAsyncioTestCase):
    async def test_export_trajectory_writes_atif(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            remote_home = root / "remote-home"
            session_dir = remote_home / "sessions" / "sess-1"
            session_dir.mkdir(parents=True)
            _write(session_dir / "snapshot.json", _sample_tree())
            logs_dir = root / "logs"
            logs_dir.mkdir()
            _write(
                logs_dir / "forge-usage.json",
                {"input_tokens": 900, "output_tokens": 100, "cost_usd": 0.02},
            )
            _write(logs_dir / "forge.log", "[tool] bash\nfinal answer\n")

            agent = ForgeAgent(logs_dir=logs_dir, model_name="openai/gpt-4o-mini")
            agent._forge_version = "v1.0.0"
            await agent._export_trajectory(_FakeEnvironment(remote_home))

            target = logs_dir / "trajectory.json"
            self.assertTrue(target.is_file())
            payload = json.loads(target.read_text(encoding="utf-8"))
            self.assertEqual(payload["agent"]["version"], "v1.0.0")
            self.assertEqual(payload["final_metrics"]["total_prompt_tokens"], 900)
            self.assertEqual(payload["steps"][0]["message"], "please fix it")
            self.assertFalse(target.with_name("trajectory.json.tmp").exists())

    async def test_export_failure_is_swallowed(self):
        with tempfile.TemporaryDirectory() as tmp:
            logs_dir = Path(tmp) / "logs"
            logs_dir.mkdir()
            agent = ForgeAgent(logs_dir=logs_dir)
            await agent._export_trajectory(_FakeEnvironment(None))
            self.assertFalse((logs_dir / "trajectory.json").exists())

    async def test_export_without_session_is_noop(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            remote_home = root / "remote-home"
            remote_home.mkdir()
            logs_dir = root / "logs"
            logs_dir.mkdir()
            agent = ForgeAgent(logs_dir=logs_dir)
            await agent._export_trajectory(_FakeEnvironment(remote_home))
            self.assertFalse((logs_dir / "trajectory.json").exists())

    async def test_run_exports_trajectory_and_populates_context(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            remote_home = root / "remote-home"
            session_dir = remote_home / "sessions" / "sess-1"
            session_dir.mkdir(parents=True)
            _write(session_dir / "snapshot.json", _sample_tree())
            logs_dir = root / "logs"
            logs_dir.mkdir()
            _write(
                logs_dir / "forge-usage.json",
                {"input_tokens": 12, "output_tokens": 3, "cost_usd": 0.5},
            )

            class FakeRunEnv(_FakeEnvironment):
                def __init__(self):
                    super().__init__(remote_home)

            env = FakeRunEnv()
            agent = ForgeAgent(logs_dir=logs_dir, model_name="openai/gpt-4o-mini")
            ctx = AgentContext()
            await agent.run("do the task", env, ctx)
            self.assertEqual(ctx.n_input_tokens, 12)
            self.assertEqual(ctx.n_output_tokens, 3)
            self.assertTrue((logs_dir / "trajectory.json").is_file())
            self.assertTrue(any(dst == "/tmp/forge-home/config.json" for _, dst in env.uploads))
            self.assertTrue(env.commands)

    async def test_run_exports_even_when_exec_fails(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            remote_home = root / "remote-home"
            session_dir = remote_home / "sessions" / "sess-1"
            session_dir.mkdir(parents=True)
            _write(session_dir / "snapshot.json", _sample_tree())
            logs_dir = root / "logs"
            logs_dir.mkdir()

            class FailingEnv(_FakeEnvironment):
                def __init__(self):
                    super().__init__(remote_home)

                async def exec(self, command, cwd=None, env=None, timeout_sec=None, user=None):
                    if "mkdir" in command:
                        return await super().exec(
                            command, cwd=cwd, env=env, timeout_sec=timeout_sec, user=user
                        )
                    self.commands.append(command)
                    raise RuntimeError("agent exited 1")

            agent = ForgeAgent(logs_dir=logs_dir)
            ctx = AgentContext()
            with self.assertRaises(RuntimeError):
                await agent.run("task", FailingEnv(), ctx)
            self.assertTrue((logs_dir / "trajectory.json").is_file())


class _InstallEnvironment(_FakeEnvironment):
    def __init__(self, version_output: str, uname: str = "x86_64\n"):
        super().__init__(None)
        self.version_output = version_output
        self.uname = uname

    async def exec(self, command, cwd=None, env=None, timeout_sec=None, user=None):
        self.commands.append(command)
        if "uname -m" in command:
            return _FakeExecResult(stdout=self.uname)
        if "--version" in command:
            return _FakeExecResult(stdout=self.version_output)
        return _FakeExecResult()


class ForgeAgentInstallGateTests(unittest.IsolatedAsyncioTestCase):
    async def _install(self, env, *, build_info, **agent_kwargs):
        import unittest.mock as mock

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            binary = root / "forge-linux-amd64"
            binary.write_bytes(b"fake")
            agent = ForgeAgent(
                logs_dir=root / "logs",
                binary_path=str(binary),
                model_name="openai/gpt-4o-mini",
                **agent_kwargs,
            )
            with mock.patch(
                "eval.harbor.forge_agent.read_forge_build_info",
                lambda _path: build_info,
            ):
                await agent.install(env)
            return agent, env

    async def test_install_validates_version_and_commit(self):
        revision = "a" * 40
        build_info = {"vcs.revision": revision, "vcs.modified": "false"}
        env = _InstallEnvironment("forge 1.1.0 (Powered by synth)\n")
        agent, env = await self._install(
            env,
            build_info=build_info,
            expected_version="v1.1.0",
            expected_commit=revision[:12],
        )
        self.assertEqual(agent.version(), "1.1.0")
        self.assertTrue(any(dst == "/usr/local/bin/forge" for _, dst in env.uploads))
        self.assertTrue(
            any("/usr/local/bin/forge --version" in cmd for cmd in env.commands),
            f"expected version check command in {env.commands!r}",
        )

    async def test_install_rejects_version_mismatch(self):
        build_info = {"vcs.revision": "a" * 40, "vcs.modified": "false"}
        env = _InstallEnvironment("forge 9.9.9 (Powered by synth)\n")
        with self.assertRaises(ForgeBinaryValidationError):
            await self._install(
                env, build_info=build_info, expected_version="1.1.0"
            )

    async def test_install_rejects_stale_or_dirty_binary_before_upload(self):
        env = _InstallEnvironment("forge 1.1.0 (Powered by synth)\n")
        with self.assertRaises(ForgeBinaryValidationError):
            await self._install(
                env,
                build_info={"vcs.revision": "b" * 40, "vcs.modified": "false"},
                expected_commit="a" * 40,
            )
        self.assertEqual(env.uploads, [])

        with self.assertRaises(ForgeBinaryValidationError):
            await self._install(
                env,
                build_info={"vcs.revision": "a" * 40, "vcs.modified": "true"},
                expected_commit="a" * 40,
            )
        self.assertEqual(env.uploads, [])

        agent, env = await self._install(
            env,
            build_info={"vcs.revision": "a" * 40, "vcs.modified": "true"},
            expected_commit="a" * 40,
            allow_dirty_binary="true",
        )
        self.assertEqual(agent.version(), "1.1.0")
        self.assertTrue(env.uploads)


if __name__ == "__main__":
    unittest.main()
