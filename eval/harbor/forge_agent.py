from __future__ import annotations

import json
import os
import shlex
import tempfile
from pathlib import Path
from typing import Any
from urllib.parse import urlparse, urlunparse

from harbor.agents.installed.base import BaseInstalledAgent, with_prompt_template
from harbor.environments.base import BaseEnvironment
from harbor.models.agent.context import AgentContext
from harbor.models.trial.paths import EnvironmentPaths

_REPO_ROOT = Path(__file__).resolve().parents[2]

_DIRECT_PRESETS = {
    "openai",
    "anthropic",
    "gemini",
    "deepseek",
    "qwen",
    "glm",
    "ollama",
    "mistral",
    "cohere",
    "azure",
    "azure-openai",
    "vertex",
    "siliconflow",
    "demo",
}

_PROVIDER_PREFIX_ALIASES = {
    "dashscope": "qwen",
    "zhipu": "glm",
    "google": "gemini",
}

_FORWARDED_API_KEY_VARS = (
    "FORGE_API_KEY",
    "SYNTH_LLM_API_KEY",
    "OPENAI_API_KEY",
    "ANTHROPIC_API_KEY",
    "DEEPSEEK_API_KEY",
    "GEMINI_API_KEY",
    "GOOGLE_API_KEY",
    "OPENROUTER_API_KEY",
    "DASHSCOPE_API_KEY",
    "ZHIPU_API_KEY",
    "MISTRAL_API_KEY",
    "COHERE_API_KEY",
    "SILICONFLOW_API_KEY",
    "AZURE_OPENAI_API_KEY",
)


def _coerce_bool(value: Any, default: bool = False) -> bool:
    if value is None:
        return default
    if isinstance(value, bool):
        return value
    if isinstance(value, (int, float)):
        return bool(value)
    s = str(value).strip().lower()
    if s in {"1", "true", "yes", "on"}:
        return True
    if s in {"0", "false", "no", "off"}:
        return False
    raise ValueError(f"Invalid boolean value: {value!r}")


def _coerce_int(value: Any, default: int) -> int:
    if value is None:
        return default
    if isinstance(value, bool):
        raise ValueError(f"Invalid integer value: {value!r}")
    return int(value)


def normalize_container_arch(uname_m: str) -> str:
    raw = uname_m.strip().lower()
    if raw in {"x86_64", "amd64"}:
        return "amd64"
    if raw in {"aarch64", "arm64"}:
        return "arm64"
    raise RuntimeError(f"Unsupported container architecture for Forge binary: {uname_m!r}")


def resolve_provider_and_model(
    model_name: str | None,
    explicit_provider: str | None = None,
    env: dict[str, str] | None = None,
) -> tuple[str, str]:
    """Resolve Forge provider and model ID from Harbor's model_name and host env."""
    env_map = env if env is not None else os.environ
    raw_model = (model_name or env_map.get("FORGE_MODEL") or "").strip()

    provider = (explicit_provider or env_map.get("FORGE_PROVIDER") or "").strip().lower()
    if not provider and "/" in raw_model:
        prefix = raw_model.split("/", 1)[0].strip().lower()
        provider = _PROVIDER_PREFIX_ALIASES.get(prefix, prefix)
    if not provider:
        provider = "openai"

    resolved_model = raw_model
    if "/" in resolved_model and provider != "openrouter":
        prefix, rest = resolved_model.split("/", 1)
        norm_prefix = _PROVIDER_PREFIX_ALIASES.get(prefix.strip().lower(), prefix.strip().lower())
        if norm_prefix == provider and rest:
            resolved_model = rest

    return provider, resolved_model


def rewrite_localhost_url(url: str, rewrite_localhost: bool = True) -> str:
    """Rewrite 127.0.0.1 / localhost to host.docker.internal for Docker containers."""
    cleaned = url.strip()
    if not cleaned or not rewrite_localhost:
        return cleaned
    parsed = urlparse(cleaned)
    hostname = (parsed.hostname or "").lower()
    if hostname not in {"127.0.0.1", "localhost", "::1"}:
        return cleaned

    netloc = "host.docker.internal"
    if parsed.port is not None:
        netloc = f"{netloc}:{parsed.port}"
    if parsed.username:
        auth = parsed.username
        if parsed.password:
            auth = f"{auth}:{parsed.password}"
        netloc = f"{auth}@{netloc}"
    return urlunparse(parsed._replace(netloc=netloc))


def resolve_base_url(
    provider: str,
    explicit_base_url: str | None = None,
    rewrite_localhost: bool = True,
    env: dict[str, str] | None = None,
) -> str:
    env_map = env if env is not None else os.environ
    candidates = [explicit_base_url, env_map.get("FORGE_BASE_URL"), env_map.get("SYNTH_LLM_BASE_URL")]
    if provider == "anthropic":
        candidates.append(env_map.get("ANTHROPIC_BASE_URL"))
    elif provider == "gemini":
        candidates.append(env_map.get("GEMINI_BASE_URL"))
    else:
        candidates.append(env_map.get("OPENAI_BASE_URL"))

    for cand in candidates:
        if cand and cand.strip():
            return rewrite_localhost_url(cand, rewrite_localhost=rewrite_localhost)
    return ""


class ForgeAgent(BaseInstalledAgent):
    """Harbor adapter that installs and runs the Forge Go CLI inside task containers."""

    def __init__(
        self,
        logs_dir: Path,
        binary_path: str | None = None,
        provider: str | None = None,
        base_url: str | None = None,
        rewrite_localhost: bool | str = True,
        max_turns: int | str = 64,
        thinking: str = "medium",
        run_code: bool | str = False,
        defer_tools: bool | str = False,
        sandbox: bool | str = False,
        sandbox_network: bool | str = True,
        **kwargs: Any,
    ):
        super().__init__(logs_dir=logs_dir, **kwargs)
        self._binary_path = Path(binary_path).expanduser() if binary_path else None
        self._explicit_provider = provider
        self._explicit_base_url = base_url
        self._rewrite_localhost = _coerce_bool(rewrite_localhost, default=True)
        self._max_turns = _coerce_int(max_turns, default=64)
        self._thinking = (thinking or "medium").strip().lower()
        self._run_code = _coerce_bool(run_code, default=False)
        self._defer_tools = _coerce_bool(defer_tools, default=False)
        self._sandbox = _coerce_bool(sandbox, default=False)
        self._sandbox_network = _coerce_bool(sandbox_network, default=True)

    @staticmethod
    def name() -> str:
        return "forge"

    def _resolve_local_binary(self, arch: str) -> Path:
        if self._binary_path is not None:
            cand = self._binary_path
        else:
            cand = _REPO_ROOT / "bin" / f"forge-linux-{arch}"
        if not cand.is_file():
            raise FileNotFoundError(
                f"Forge Linux binary not found at {cand}. "
                f"Build it first with: .\\eval\\harbor\\build_linux_binary.ps1 -Arch {arch} "
                f"(or ./eval/harbor/build_linux_binary.sh {arch})"
            )
        return cand

    async def install(self, environment: BaseEnvironment) -> None:
        arch_res = await self.exec_as_root(environment, "uname -m")
        arch = normalize_container_arch(arch_res.stdout or "")
        local_bin = self._resolve_local_binary(arch)

        await environment.upload_file(local_bin, "/usr/local/bin/forge")
        await self.exec_as_root(environment, "chmod 0755 /usr/local/bin/forge")
        await self.exec_as_agent(environment, "/usr/local/bin/forge --version")

    def build_cli_args(self) -> list[str]:
        args = [
            "/usr/local/bin/forge",
            "-p",
            "--yes",
            "--approval",
            "never",
            "--max-turns",
            str(self._max_turns),
            "--thinking",
            self._thinking,
        ]
        if self._run_code:
            args.append("--run-code")
        if self._defer_tools:
            args.append("--defer-tools")
        return args

    def build_forge_config(self) -> dict[str, Any]:
        return {
            "sandbox": self._sandbox,
            "sandboxNetwork": self._sandbox_network,
        }

    def build_container_env(self, host_env: dict[str, str] | None = None) -> dict[str, str]:
        env_map = host_env if host_env is not None else os.environ
        provider, model = resolve_provider_and_model(
            self.model_name,
            explicit_provider=self._explicit_provider,
            env=env_map,
        )
        container_env: dict[str, str] = {
            "FORGE_PROVIDER": provider,
            "FORGE_HOME": "/tmp/forge-home",
            "FORGE_USAGE_JSON": (EnvironmentPaths.agent_dir / "forge-usage.json").as_posix(),
        }
        if model:
            container_env["FORGE_MODEL"] = model

        base_url = resolve_base_url(
            provider,
            explicit_base_url=self._explicit_base_url,
            rewrite_localhost=self._rewrite_localhost,
            env=env_map,
        )
        if base_url:
            container_env["FORGE_BASE_URL"] = base_url

        for key in _FORWARDED_API_KEY_VARS:
            val = env_map.get(key)
            if val:
                container_env[key] = val

        return container_env

    def populate_context_post_run(self, context: AgentContext) -> None:
        usage_file = self.logs_dir / "forge-usage.json"
        if not usage_file.is_file():
            return
        try:
            data = json.loads(usage_file.read_text(encoding="utf-8"))
        except (OSError, json.JSONDecodeError):
            return

        input_tokens = int(data.get("input_tokens") or 0)
        output_tokens = int(data.get("output_tokens") or 0)
        cache_read = int(data.get("cache_read_tokens") or 0)
        cache_create = int(data.get("cache_creation_tokens") or 0)
        cost_usd = data.get("cost_usd")

        context.n_input_tokens = input_tokens
        context.n_output_tokens = output_tokens
        context.n_cache_tokens = cache_read + cache_create
        if cost_usd is not None:
            context.cost_usd = float(cost_usd)

    @with_prompt_template
    async def run(
        self,
        instruction: str,
        environment: BaseEnvironment,
        context: AgentContext,
    ) -> None:
        await self.exec_as_agent(environment, "mkdir -p /tmp/forge-home")
        with tempfile.TemporaryDirectory(prefix="harbor-forge-prompt-") as tmp_dir:
            tmp_path = Path(tmp_dir)
            prompt_file = tmp_path / "prompt.txt"
            prompt_file.write_text(instruction, encoding="utf-8")
            await environment.upload_file(prompt_file, "/tmp/forge_prompt.txt")

            config_file = tmp_path / "config.json"
            config_file.write_text(
                json.dumps(self.build_forge_config(), indent=2),
                encoding="utf-8",
            )
            await environment.upload_file(config_file, "/tmp/forge-home/config.json")

        cmd_str = " ".join(shlex.quote(arg) for arg in self.build_cli_args())
        log_path = (EnvironmentPaths.agent_dir / "forge.log").as_posix()
        full_cmd = f"{cmd_str} < /tmp/forge_prompt.txt > {shlex.quote(log_path)} 2>&1"

        try:
            await self.exec_as_agent(
                environment,
                command=full_cmd,
                env=self.build_container_env(),
            )
        finally:
            self.populate_context_post_run(context)
