import json
import tempfile
import unittest
from pathlib import Path

from harbor.models.agent.context import AgentContext

from eval.harbor.forge_agent import (
    ForgeAgent,
    normalize_container_arch,
    resolve_base_url,
    resolve_provider_and_model,
    rewrite_localhost_url,
)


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


if __name__ == "__main__":
    unittest.main()
