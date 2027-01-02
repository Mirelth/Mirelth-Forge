from __future__ import annotations

import json
import logging
import os
import re
import shlex
import shutil
import subprocess
import tempfile
from datetime import datetime, timezone
from pathlib import Path, PurePosixPath
from typing import Any
from urllib.parse import urlparse, urlunparse

logger = logging.getLogger(__name__)

try:  # pragma: no cover - exercised when harbor is installed
    from harbor.agents.capabilities import AgentCapabilities
    from harbor.agents.installed.base import BaseInstalledAgent, with_prompt_template
    from harbor.environments.base import BaseEnvironment
    from harbor.models.agent.context import AgentContext
    from harbor.models.trial.paths import EnvironmentPaths

    HARBOR_AVAILABLE = True
except ImportError:  # pragma: no cover - fallback keeps unit tests runnable offline
    HARBOR_AVAILABLE = False

    class AgentCapabilities:  # type: ignore[no-redef]
        def __init__(self, **kwargs: Any):
            self.atif = bool(kwargs.get("atif", False))
            self.base_url = bool(kwargs.get("base_url", False))

    class BaseEnvironment:  # type: ignore[no-redef]
        pass

    class AgentContext:  # type: ignore[no-redef]
        def __init__(self) -> None:
            self.n_input_tokens = None
            self.n_output_tokens = None
            self.n_cache_tokens = None
            self.cost_usd = None

    class EnvironmentPaths:  # type: ignore[no-redef]
        agent_dir = PurePosixPath("/logs/agent")

    class BaseInstalledAgent:  # type: ignore[no-redef]
        def __init__(
            self,
            logs_dir: Path,
            model_name: str | None = None,
            **kwargs: Any,
        ):
            self.logs_dir = Path(logs_dir)
            self.model_name = model_name

        def version(self) -> str | None:
            return None

        async def exec_as_agent(self, environment, command, **kwargs: Any):
            runner = getattr(environment, "exec_as_agent", None)
            if runner is None:
                raise RuntimeError("exec_as_agent requires a Harbor environment")
            return await runner(command, **kwargs)

        async def exec_as_root(self, environment, command, **kwargs: Any):
            return await self.exec_as_agent(environment, command, **kwargs)

    def with_prompt_template(func):  # type: ignore[no-redef]
        return func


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

# Experiment/ablation switches forwarded from the host environment so Harbor
# A/B runs can toggle observation masking, duplicate guard, native loop,
# reasoning replay and prompt profile without rebuilding the binary.
_FORWARDED_FORGE_ENV_VARS = (
    "FORGE_OBS_MASK",
    "FORGE_DUP_GUARD",
    "FORGE_NATIVE_LOOP",
    "FORGE_REASONING_STRATEGY",
    "FORGE_PROMPT_PROFILE",
)

_DEFAULT_MAX_TURNS = 128
_DEFAULT_TOOL_PROFILE = "headless"
_VALID_TOOL_PROFILES = {"full", "coding", "headless", "desktop"}
_VALID_VERIFY_MODES = {"off", "auto", "always"}
_ATIF_SCHEMA_VERSION = "ATIF-v1.5"
_VERSION_PATTERN = re.compile(r"v?\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.\-]+)?")
_FORGE_VERSION_OUTPUT_RE = re.compile(
    r"^\s*forge\s+(v?\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.\-]+)?)\b",
    re.IGNORECASE,
)


class ForgeBinaryValidationError(RuntimeError):
    """Raised when the Forge binary fails the version/commit validation gate."""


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


def _coerce_verify_mode(value: Any) -> str | None:
    if value is None:
        return None
    text = str(value).strip().lower()
    if not text:
        return None
    if text not in _VALID_VERIFY_MODES:
        raise ValueError(
            f"Invalid verify: {value!r}; expected one of {sorted(_VALID_VERIFY_MODES)}"
        )
    return text


def _coerce_int(value: Any, default: int) -> int:
    if value is None:
        return default
    if isinstance(value, bool):
        raise ValueError(f"Invalid integer value: {value!r}")
    return int(value)


_TURN_TIME_BUDGET_FLOOR_SEC = 60
_TURN_TIME_BUDGET_RATIO = 0.90


def resolve_turn_time_budget_sec(agent_timeout_sec: Any) -> int | None:
    """Compute FORGE_TURN_TIME_BUDGET_SEC from Harbor's agent_timeout_sec.

    Returns the 90% wall-clock watermark for a positive timeout, or ``None``
    when no timeout is configured (leaving the in-CLI budget disabled). The
    60s floor is only applied when the timeout is larger than the floor, so a
    short timeout never produces a budget that exceeds the Harbor deadline.
    """
    if agent_timeout_sec is None:
        return None
    if isinstance(agent_timeout_sec, bool):
        raise ValueError(f"Invalid agent_timeout_sec: {agent_timeout_sec!r}")
    if isinstance(agent_timeout_sec, str):
        text = agent_timeout_sec.strip()
        if not text:
            return None
        try:
            timeout = float(text)
        except ValueError as exc:
            raise ValueError(
                f"Invalid agent_timeout_sec: {agent_timeout_sec!r}"
            ) from exc
    elif isinstance(agent_timeout_sec, (int, float)):
        timeout = float(agent_timeout_sec)
    else:
        raise ValueError(f"Invalid agent_timeout_sec: {agent_timeout_sec!r}")
    if timeout <= 0:
        return None
    budget = int(timeout * _TURN_TIME_BUDGET_RATIO)
    if budget < _TURN_TIME_BUDGET_FLOOR_SEC and timeout > _TURN_TIME_BUDGET_FLOOR_SEC:
        budget = _TURN_TIME_BUDGET_FLOOR_SEC
    if budget >= timeout:
        budget = int(timeout) - 1
    return budget if budget > 0 else None


def parse_task_agent_timeout(task_dir: Path | str) -> float | None:
    """Read the per-task agent timeout from Harbor's ``task.toml``/``task.yaml``.

    Returns the configured seconds (e.g. 900/1200/1800 for Terminal-Bench 2.0)
    or ``None`` when the task does not declare one.
    """
    root = Path(task_dir)
    toml_path = root / "task.toml"
    if toml_path.is_file():
        try:
            raw = toml_path.read_text(encoding="utf-8", errors="replace")
        except OSError:
            raw = ""
        if raw:
            try:
                import tomllib

                data = tomllib.loads(raw)
                agent = data.get("agent") if isinstance(data, dict) else None
                if isinstance(agent, dict):
                    value = agent.get("timeout_sec")
                    if (
                        isinstance(value, (int, float))
                        and not isinstance(value, bool)
                        and value > 0
                    ):
                        return float(value)
            except Exception:
                pass
            match = re.search(r"(?ms)^\[agent\]\s*(.*?)(?=^\[|\Z)", raw)
            if match:
                value_match = re.search(
                    r"(?m)^\s*timeout_sec\s*=\s*([0-9]+(?:\.[0-9]+)?)", match.group(1)
                )
                if value_match:
                    value = float(value_match.group(1))
                    if value > 0:
                        return value
    yaml_path = root / "task.yaml"
    if yaml_path.is_file():
        try:
            raw = yaml_path.read_text(encoding="utf-8", errors="replace")
        except OSError:
            raw = ""
        match = re.search(
            r"(?m)^\s*max_agent_timeout_sec\s*:\s*([0-9]+(?:\.[0-9]+)?)", raw
        )
        if match:
            value = float(match.group(1))
            if value > 0:
                return value
    return None


def _positive_number(value: Any) -> float | None:
    if isinstance(value, bool) or value is None:
        return None
    try:
        number = float(value)
    except (TypeError, ValueError):
        return None
    return number if number > 0 else None


def resolve_task_agent_timeout(environment: Any) -> float | None:
    """Resolve the effective per-task agent timeout from Harbor's environment.

    Harbor keeps the downloaded task at ``<task_dir>/task.toml`` with the
    environment at ``<task_dir>/environment``. Trial overrides/multipliers from
    ``config.json`` are applied the same way Harbor's trial computes the
    effective deadline. Returns ``None`` when no task timeout is available.
    """
    if environment is None:
        return None
    for attr in ("agent_timeout_sec", "timeout_sec"):
        direct = _positive_number(getattr(environment, attr, None))
        if direct is not None:
            return direct
    env_dir = getattr(environment, "environment_dir", None)
    if env_dir is None:
        return None
    env_path = Path(env_dir)
    base = parse_task_agent_timeout(env_path.parent)
    if base is None:
        base = parse_task_agent_timeout(env_path)
    if base is None:
        return None
    override = max_sec = multiplier = None
    trial_paths = getattr(environment, "trial_paths", None)
    trial_dir = getattr(trial_paths, "trial_dir", None)
    if trial_dir is not None:
        cfg = _read_json(Path(trial_dir) / "config.json")
        if isinstance(cfg, dict):
            agent_cfg = cfg.get("agent") if isinstance(cfg.get("agent"), dict) else {}
            override = _positive_number(agent_cfg.get("override_timeout_sec"))
            max_sec = _positive_number(agent_cfg.get("max_timeout_sec"))
            multiplier = _positive_number(cfg.get("agent_timeout_multiplier"))
            if multiplier is None:
                multiplier = _positive_number(cfg.get("timeout_multiplier"))
    effective = override if override is not None else base
    if max_sec is not None:
        effective = min(effective, max_sec)
    if multiplier is not None:
        effective = effective * multiplier
    return effective if effective > 0 else None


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


def parse_forge_version(output: str | None) -> str:
    """Extract a semantic version from `forge --version` output."""
    if not output:
        return "unknown"
    match = _VERSION_PATTERN.search(output)
    return match.group(0) if match else output.strip().splitlines()[0][:80] or "unknown"


def _normalize_version(version: str | None) -> str:
    text = (version or "").strip()
    return text[1:] if text[:1] in {"v", "V"} else text


def parse_forge_cli_version(output: str | None) -> str:
    """Strictly parse the version from ``forge <version> (...)`` output."""
    match = _FORGE_VERSION_OUTPUT_RE.search(output or "")
    if not match:
        raise ForgeBinaryValidationError(
            f"unexpected `forge --version` output: {(output or '').strip()[:120]!r}"
        )
    return match.group(1)


def validate_forge_version_output(
    output: str | None, expected_version: str | None = None
) -> str:
    """Validate `forge --version` output and optionally match the expected version."""
    version = parse_forge_cli_version(output)
    if expected_version and _normalize_version(version) != _normalize_version(expected_version):
        raise ForgeBinaryValidationError(
            f"forge --version mismatch: got {version}, expected {expected_version}"
        )
    return version


def parse_go_build_info(output: str) -> dict[str, str]:
    """Parse ``go version -m`` build settings (including vcs.revision/vcs.modified)."""
    settings: dict[str, str] = {}
    for line in (output or "").splitlines():
        stripped = line.strip()
        if not stripped.startswith("build\t"):
            continue
        entry = stripped[len("build\t") :]
        if "=" not in entry:
            continue
        key, value = entry.split("=", 1)
        settings[key.strip()] = value.strip()
    return settings


def parse_go_build_info_bytes(data: bytes) -> dict[str, str]:
    """Parse inline Go build info embedded in a compiled binary.

    Go >= 1.18 embeds ``\\xff Go buildinf:`` followed by pointer size, flags,
    two reserved pointer slots, and varint-length-prefixed version/modinfo
    strings. This avoids requiring the host ``go`` toolchain during install.
    """
    magic = b"\xff Go buildinf:"
    idx = data.find(magic)
    if idx < 0 or idx + 16 > len(data):
        raise ForgeBinaryValidationError("binary has no embedded Go build info")
    ptr_size = data[idx + 14]
    flags = data[idx + 15]
    if ptr_size not in (4, 8):
        raise ForgeBinaryValidationError(
            f"invalid Go build info pointer size: {ptr_size}"
        )
    if not (flags & 2):
        raise ForgeBinaryValidationError(
            "binary uses pointer-based Go build info; cannot parse offline"
        )
    pos = idx + 16 + 2 * ptr_size

    def read_uvarint(position: int) -> tuple[int, int]:
        value = shift = 0
        while True:
            if position >= len(data):
                raise ForgeBinaryValidationError("truncated Go build info")
            byte = data[position]
            position += 1
            if byte < 0x80:
                return value | (byte << shift), position
            value |= (byte & 0x7F) << shift
            shift += 7
            if shift > 63:
                raise ForgeBinaryValidationError("invalid Go build info varint")

    version_len, pos = read_uvarint(pos)
    pos += version_len
    mod_len, pos = read_uvarint(pos)
    if pos + mod_len > len(data):
        raise ForgeBinaryValidationError("truncated Go build info modinfo")
    modinfo = data[pos : pos + mod_len].decode("utf-8", errors="replace")
    settings: dict[str, str] = {}
    for line in modinfo.splitlines():
        if not line.startswith("build\t"):
            continue
        entry = line[len("build\t") :]
        if "=" not in entry:
            continue
        key, value = entry.split("=", 1)
        settings[key.strip()] = value.strip()
    return settings


def read_forge_build_info(binary_path: Path | str, *, runner=None) -> dict[str, str]:
    """Read embedded Go build info from a compiled Forge binary.

    Prefers parsing the inline build info straight from the binary so install
    does not depend on a host ``go`` toolchain; falls back to ``go version -m``
    when the binary uses the legacy pointer format.
    """
    path = Path(binary_path).expanduser()
    if not path.is_file():
        raise ForgeBinaryValidationError(f"Forge binary not found: {path}")
    if runner is None:
        try:
            settings = parse_go_build_info_bytes(path.read_bytes())
        except OSError as exc:
            raise ForgeBinaryValidationError(f"failed to read {path}: {exc}") from exc
        except ForgeBinaryValidationError:
            settings = {}
        if settings.get("vcs.revision"):
            return settings
    go_bin = shutil.which("go")
    if not go_bin:
        raise ForgeBinaryValidationError(
            "go toolchain not found on PATH and the binary has no parseable inline "
            f"vcs.revision build info: {path}. Install Go or rebuild with a modern "
            "Go toolchain that embeds inline build info."
        )
    run = runner or subprocess.run
    try:
        proc = run(
            [go_bin, "version", "-m", str(path)],
            capture_output=True,
            text=True,
            timeout=30,
        )
    except (OSError, subprocess.SubprocessError) as exc:
        raise ForgeBinaryValidationError(f"failed to inspect {path}: {exc}") from exc
    if getattr(proc, "returncode", 1) != 0:
        raise ForgeBinaryValidationError(
            f"`go version -m {path}` failed: {(getattr(proc, 'stderr', '') or '').strip()[:200]}"
        )
    settings = parse_go_build_info(getattr(proc, "stdout", "") or "")
    if not settings.get("vcs.revision"):
        raise ForgeBinaryValidationError(
            f"{path} has no embedded vcs.revision; rebuild with go build from a git checkout "
            "(do not pass -buildvcs=false)."
        )
    return settings


def validate_forge_binary_identity(
    binary_path: Path | str,
    *,
    expected_version: str | None = None,
    expected_commit: str | None = None,
    allow_dirty: bool = False,
    build_info_reader=None,
) -> dict[str, Any]:
    """Verify a Forge binary was built from the expected commit and a clean tree.

    Returns an identity dict. Raises :class:`ForgeBinaryValidationError` when the
    binary is missing, lacks build VCS metadata, was built from a dirty worktree,
    or its embedded ``vcs.revision`` disagrees with ``expected_commit``.
    """
    path = Path(binary_path).expanduser()
    if not path.is_file():
        raise ForgeBinaryValidationError(
            f"Forge binary not found: {path}. Build it first with: "
            ".\\eval\\harbor\\build_linux_binary.ps1 (or ./eval/harbor/build_linux_binary.sh)"
        )
    reader = build_info_reader or read_forge_build_info
    settings = reader(path)
    revision = str(settings.get("vcs.revision") or "").strip().lower()
    modified = str(settings.get("vcs.modified") or "false").strip().lower() in {
        "1",
        "true",
        "yes",
    }
    if not revision:
        raise ForgeBinaryValidationError(
            f"{path} has no embedded vcs.revision; rebuild with go build from a git checkout"
        )
    commit = (expected_commit or "").strip().lower()
    if commit and commit != "head" and not (
        revision.startswith(commit) or commit.startswith(revision)
    ):
        raise ForgeBinaryValidationError(
            f"Forge binary {path} was built from commit {revision[:12]} but expected "
            f"{commit[:12]}. Rebuild the binary at the current commit: "
            ".\\eval\\harbor\\build_linux_binary.ps1 (or ./eval/harbor/build_linux_binary.sh)"
        )
    if modified and not allow_dirty:
        raise ForgeBinaryValidationError(
            f"Forge binary {path} reports vcs.modified=true (built from a dirty worktree). "
            "Commit changes and rebuild, or pass --allow-dirty-binary / "
            "FORGE_ALLOW_DIRTY_BINARY=1 for explicit experiments."
        )
    return {
        "path": str(path),
        "revision": revision,
        "revision_short": revision[:12],
        "modified": modified,
        "vcs_time": str(settings.get("vcs.time") or ""),
        "goos": str(settings.get("GOOS") or ""),
        "goarch": str(settings.get("GOARCH") or ""),
        "expected_version": expected_version or None,
        "expected_commit": commit or None,
    }


# ---------------------------------------------------------------------------
# Forge session loading and ATIF conversion
# ---------------------------------------------------------------------------


def _read_json(path: Path) -> Any:
    try:
        return json.loads(path.read_text(encoding="utf-8"))
    except (OSError, UnicodeDecodeError, json.JSONDecodeError):
        return None


def _replay_session_events(tree: dict[str, Any], events_path: Path) -> dict[str, Any]:
    nodes = tree.get("nodes")
    if not isinstance(nodes, dict):
        nodes = {}
        tree["nodes"] = nodes
    branches = tree.get("branches")
    if not isinstance(branches, dict):
        branches = {}
        tree["branches"] = branches
    order = tree.get("order")
    if not isinstance(order, list):
        order = []
        tree["order"] = order

    try:
        lines = events_path.read_text(encoding="utf-8", errors="replace").splitlines()
    except OSError:
        return tree

    for line in lines:
        line = line.strip()
        if not line:
            continue
        try:
            ev = json.loads(line)
        except json.JSONDecodeError:
            continue
        if not isinstance(ev, dict):
            continue
        kind = ev.get("type")
        data = ev.get("data")
        if not isinstance(data, dict):
            continue
        if kind == "init":
            if not tree.get("id") and data.get("id"):
                tree["id"] = data["id"]
            for src, dst in (
                ("title", "title"),
                ("cwd", "cwd"),
                ("currentBranch", "currentBranch"),
                ("createdAt", "createdAt"),
            ):
                if not tree.get(dst) and data.get(src) is not None:
                    tree[dst] = data[src]
        elif kind == "node":
            node = data
            nid = node.get("id")
            if not nid:
                continue
            if nid not in nodes:
                order.append(nid)
            nodes[nid] = node
        elif kind == "branch":
            name = data.get("name")
            if name:
                branches[name] = data.get("head", "")
        elif kind == "head":
            tree["headId"] = data.get("head", "")
            if data.get("currentBranch"):
                tree["currentBranch"] = data["currentBranch"]
        elif kind == "title":
            tree["title"] = data.get("title", tree.get("title", ""))
        elif kind == "usage":
            if data.get("input") is not None:
                tree["usageInput"] = data["input"]
            if data.get("output") is not None:
                tree["usageOutput"] = data["output"]
            if data.get("costUsd") is not None:
                tree["costUsd"] = data["costUsd"]
    return tree


def load_forge_session(path: Path | str) -> dict[str, Any] | None:
    """Load a Forge session from a session directory, snapshot, events, or legacy JSON."""
    target = Path(path)
    if not target.exists():
        return None
    tree: dict[str, Any] | None = None
    if target.is_dir():
        snap_path = target / "snapshot.json"
        events_path = target / "events.jsonl"
        snap = _read_json(snap_path) if snap_path.is_file() else None
        if isinstance(snap, dict):
            inner = snap.get("tree")
            tree = inner if isinstance(inner, dict) else snap
        if events_path.is_file():
            if tree is None:
                tree = {"id": target.name, "nodes": {}, "branches": {}, "order": []}
            tree = _replay_session_events(dict(tree), events_path)
        return tree
    if target.is_file():
        if target.suffix == ".jsonl":
            tree = {"id": target.parent.name, "nodes": {}, "branches": {}, "order": []}
            return _replay_session_events(tree, target)
        payload = _read_json(target)
        if isinstance(payload, dict):
            inner = payload.get("tree")
            if isinstance(inner, dict) and "nodes" not in payload:
                return inner
            return payload
        return None
    return None


def find_latest_forge_session(session_root: Path | str) -> Path | None:
    """Return the newest Forge session directory or legacy session JSON under a Forge home."""
    root = Path(session_root)
    if root.is_file():
        return root
    if not root.is_dir():
        return None
    base = root / "sessions" if (root / "sessions").is_dir() else root
    if not base.is_dir():
        return None

    candidates: list[tuple[int, float, Path]] = []
    for child in base.iterdir():
        try:
            if child.is_dir():
                stamps = [
                    p.stat().st_mtime
                    for p in (child / "snapshot.json", child / "events.jsonl")
                    if p.is_file()
                ]
                if stamps:
                    # Prefer the directory (events log) when timestamps tie.
                    candidates.append((2, max(stamps), child))
            elif child.is_file() and child.suffix == ".json" and child.name != "config.json":
                candidates.append((1, child.stat().st_mtime, child))
        except OSError:
            continue
    if not candidates:
        return None
    candidates.sort(key=lambda item: (item[1], item[0]))
    return candidates[-1][2]


def _session_chain(session: dict[str, Any]) -> list[dict[str, Any]]:
    nodes_raw = session.get("nodes")
    nodes: dict[str, dict[str, Any]] = {}
    if isinstance(nodes_raw, dict):
        for nid, node in nodes_raw.items():
            if isinstance(node, dict):
                copy = dict(node)
                copy.setdefault("id", nid)
                nodes[str(nid)] = copy
    elif isinstance(nodes_raw, list):
        for node in nodes_raw:
            if isinstance(node, dict) and node.get("id") is not None:
                nodes[str(node["id"])] = node
    if not nodes:
        return []

    order = [str(x) for x in session.get("order") or [] if str(x) in nodes]
    branches = session.get("branches") if isinstance(session.get("branches"), dict) else {}
    head = (
        session.get("headId")
        or session.get("head_id")
        or branches.get(session.get("currentBranch"))
        or (order[-1] if order else None)
    )
    if not head or str(head) not in nodes:
        if order:
            head = order[-1]
        else:
            head = max(
                nodes,
                key=lambda nid: nodes[nid].get("createdAt") or nodes[nid].get("created_at") or 0,
            )

    chain: list[dict[str, Any]] = []
    seen: set[str] = set()
    current = str(head)
    while current and current in nodes and current not in seen:
        seen.add(current)
        node = nodes[current]
        chain.append(node)
        parent = node.get("parentId") or node.get("parent_id") or ""
        current = str(parent) if parent is not None else ""
    chain.reverse()
    return chain


def _timestamp_iso(value: Any) -> str | None:
    if value is None or value == "":
        return None
    if isinstance(value, (int, float)):
        seconds = float(value)
        if seconds > 1e12:  # milliseconds since epoch
            seconds /= 1000.0
        try:
            return datetime.fromtimestamp(seconds, tz=timezone.utc).isoformat().replace("+00:00", "Z")
        except (OverflowError, OSError, ValueError):
            return None
    if isinstance(value, str):
        text = value.strip()
        if not text:
            return None
        try:
            return datetime.fromisoformat(text.replace("Z", "+00:00")).isoformat().replace("+00:00", "Z")
        except ValueError:
            return None
    return None


def _as_text(value: Any) -> str:
    if value is None:
        return ""
    if isinstance(value, str):
        return value
    if isinstance(value, list):
        parts: list[str] = []
        for item in value:
            if isinstance(item, dict):
                parts.append(str(item.get("text") or item.get("content") or ""))
            else:
                parts.append(_as_text(item))
        return "\n".join(p for p in parts if p)
    try:
        return json.dumps(value, ensure_ascii=False)
    except (TypeError, ValueError):
        return str(value)


def _parse_arguments(raw: Any) -> dict[str, Any]:
    if raw is None:
        return {}
    if isinstance(raw, dict):
        return raw
    if isinstance(raw, str):
        text = raw.strip()
        if not text:
            return {}
        try:
            parsed = json.loads(text)
        except json.JSONDecodeError:
            return {"input": raw}
        return parsed if isinstance(parsed, dict) else {"input": parsed}
    return {"input": raw}


def _normalize_tool_call(raw: Any, default_id: str) -> dict[str, Any] | None:
    if isinstance(raw, str):
        return {"tool_call_id": default_id, "function_name": raw, "arguments": {}}
    if not isinstance(raw, dict):
        return None
    call_id = (
        raw.get("id")
        or raw.get("tool_call_id")
        or raw.get("toolCallId")
        or default_id
    )
    function = raw.get("function") if isinstance(raw.get("function"), dict) else {}
    name = (
        raw.get("name")
        or function.get("name")
        or raw.get("function_name")
        or raw.get("tool")
        or "unknown"
    )
    args_source = raw.get("arguments")
    if args_source is None:
        args_source = function.get("arguments")
    if args_source is None:
        args_source = raw.get("args", raw.get("input", {}))
    return {
        "tool_call_id": str(call_id),
        "function_name": str(name),
        "arguments": _parse_arguments(args_source),
    }


def _normalize_observation_result(raw: Any, default_call_id: str) -> dict[str, Any]:
    if isinstance(raw, dict):
        call_id = (
            raw.get("source_call_id")
            or raw.get("tool_call_id")
            or raw.get("toolCallId")
            or raw.get("call_id")
        )
        content = None
        for key in ("content", "output", "result", "text"):
            if raw.get(key) is not None:
                content = _as_text(raw[key])
                break
        if content is None:
            content = ""
        extra: dict[str, Any] = {}
        output_ref = raw.get("outputRef") or raw.get("output_ref")
        if output_ref:
            extra["output_ref"] = str(output_ref)
            if not content:
                content = f"[output stored: {output_ref}]"
        if raw.get("isError") is True or raw.get("is_error") is True:
            extra["is_error"] = True
        error_code = raw.get("errorCode") or raw.get("error_code")
        if error_code:
            extra["error_code"] = str(error_code)
        if raw.get("truncated") is True:
            extra["truncated"] = True
        duration_ms = raw.get("durationMs", raw.get("duration_ms"))
        if (
            isinstance(duration_ms, (int, float))
            and not isinstance(duration_ms, bool)
            and duration_ms > 0
        ):
            extra["duration_ms"] = int(duration_ms)
        result: dict[str, Any] = {
            "source_call_id": str(call_id) if call_id else default_call_id,
            "content": content,
        }
        if extra:
            result["extra"] = extra
        return result
    return {"source_call_id": default_call_id, "content": _as_text(raw)}


def _extract_tool_results(node: dict[str, Any], call_ids: list[str]) -> list[dict[str, Any]]:
    raw = node.get("toolResults")
    if raw is None:
        raw = node.get("tool_results")
    if raw is None:
        raw = node.get("observation")
    if isinstance(raw, dict):
        raw = raw.get("results", [raw])
    if not isinstance(raw, list):
        return []
    results: list[dict[str, Any]] = []
    for idx, item in enumerate(raw):
        default_id = call_ids[idx] if idx < len(call_ids) else (call_ids[0] if len(call_ids) == 1 else "")
        results.append(_normalize_observation_result(item, default_id))
    return results


def _node_metrics(node: dict[str, Any]) -> dict[str, Any] | None:
    candidates = [node.get("metrics"), node.get("usage"), node]
    prompt = completion = cached = cost = cache_create = None
    for source in candidates:
        if not isinstance(source, dict):
            continue
        if prompt is None:
            for key in ("prompt_tokens", "promptTokens", "input_tokens", "inputTokens", "input"):
                if source.get(key) is not None:
                    prompt = source[key]
                    break
        if completion is None:
            for key in ("completion_tokens", "completionTokens", "output_tokens", "outputTokens", "output"):
                if source.get(key) is not None:
                    completion = source[key]
                    break
        if cached is None:
            for key in ("cached_tokens", "cachedTokens", "cache_read_tokens", "cacheReadTokens"):
                if source.get(key) is not None:
                    cached = source[key]
                    break
        if cache_create is None:
            for key in ("cache_creation_tokens", "cacheCreationTokens"):
                if source.get(key) is not None:
                    cache_create = source[key]
                    break
        if cost is None:
            for key in ("cost_usd", "costUsd", "cost"):
                if source.get(key) is not None:
                    cost = source[key]
                    break
    metrics: dict[str, Any] = {}
    if isinstance(prompt, (int, float)):
        metrics["prompt_tokens"] = int(prompt)
    if isinstance(completion, (int, float)):
        metrics["completion_tokens"] = int(completion)
    if isinstance(cached, (int, float)):
        metrics["cached_tokens"] = int(cached)
    if isinstance(cost, (int, float)):
        metrics["cost_usd"] = float(cost)
    if isinstance(cache_create, (int, float)):
        metrics["extra"] = {"cache_creation_tokens": int(cache_create)}
    return metrics or None


def _normalize_usage(usage: dict[str, Any] | None) -> dict[str, Any]:
    if not isinstance(usage, dict):
        return {}
    out: dict[str, Any] = {}
    mapping = {
        "input_tokens": "prompt",
        "prompt_tokens": "prompt",
        "total_prompt_tokens": "prompt",
        "output_tokens": "completion",
        "completion_tokens": "completion",
        "total_completion_tokens": "completion",
        "cache_read_tokens": "cached",
        "cached_tokens": "cached",
        "total_cached_tokens": "cached",
        "cache_creation_tokens": "cache_create",
        "cost_usd": "cost",
        "total_cost_usd": "cost",
    }
    for key, target in mapping.items():
        value = usage.get(key)
        if isinstance(value, bool):
            continue
        if isinstance(value, (int, float)) and target not in out:
            out[target] = float(value) if target == "cost" else int(value)
    return out


def forge_session_to_atif(
    session: dict[str, Any] | None,
    usage: dict[str, Any] | None = None,
    *,
    model_name: str | None = None,
    agent_name: str = "forge",
    agent_version: str | None = None,
    session_id: str | None = None,
) -> dict[str, Any] | None:
    """Convert a Forge session tree into an ATIF trajectory dictionary.

    Tool calls, results, per-turn usage and model metadata are read directly
    from the structured ``toolCalls``/``toolResults``/``usage``/``model`` node
    fields persisted in the session. Returns None when the session carries no
    messages to export.
    """
    if not isinstance(session, dict):
        return None
    chain = _session_chain(session)
    if not chain:
        return None

    steps: list[dict[str, Any]] = []
    step_by_node: dict[str, dict[str, Any]] = {}
    last_agent_step: dict[str, Any] | None = None
    saw_step_usage = False

    def ensure_agent_step() -> dict[str, Any]:
        nonlocal last_agent_step
        if last_agent_step is None:
            step = {"step_id": len(steps) + 1, "source": "agent", "message": ""}
            steps.append(step)
            last_agent_step = step
        return last_agent_step

    def add_observation(step: dict[str, Any], results: list[dict[str, Any]]) -> None:
        if not results:
            return
        obs = step.get("observation")
        if not isinstance(obs, dict):
            obs = {"results": []}
            step["observation"] = obs
        obs["results"].extend(results)

    for node in chain:
        role = str(node.get("role") or "").strip().lower()
        content = _as_text(node.get("content"))
        timestamp = _timestamp_iso(
            node.get("createdAt") or node.get("created_at") or node.get("timestamp")
        )
        node_id = str(node.get("id") or "")

        if role in ("user", "system"):
            step: dict[str, Any] = {
                "step_id": len(steps) + 1,
                "source": "system" if role == "system" else "user",
                "message": content,
            }
            if timestamp:
                step["timestamp"] = timestamp
            steps.append(step)
            if node_id:
                step_by_node[node_id] = step
            continue

        if role == "tool":
            parent = str(node.get("parentId") or node.get("parent_id") or "")
            target = step_by_node.get(parent) or last_agent_step
            if target is None or target.get("source") != "agent":
                target = ensure_agent_step()
            call_id = (
                node.get("toolCallId")
                or node.get("tool_call_id")
                or node.get("callId")
                or ""
            )
            result: dict[str, Any] = {
                "source_call_id": str(call_id) if call_id else None,
                "content": content,
            }
            add_observation(target, [result])
            continue

        # assistant / info / summary nodes map to ATIF agent steps
        step = {
            "step_id": len(steps) + 1,
            "source": "agent",
            "message": content,
        }
        if timestamp:
            step["timestamp"] = timestamp
        reasoning = node.get("reasoning")
        if reasoning is None:
            reasoning = node.get("reasoning_content")
        reasoning_text = _as_text(reasoning)
        if reasoning_text:
            step["reasoning_content"] = reasoning_text

        raw_calls = node.get("toolCalls")
        if raw_calls is None:
            raw_calls = node.get("tool_calls")
        calls: list[dict[str, Any]] = []
        if isinstance(raw_calls, list):
            for idx, raw_call in enumerate(raw_calls):
                normalized = _normalize_tool_call(raw_call, f"call_{len(steps) + 1}_{idx + 1}")
                if normalized:
                    calls.append(normalized)
        if calls:
            step["tool_calls"] = calls

        node_model = node.get("model") or node.get("model_name")
        if node_model:
            step["model_name"] = str(node_model)
        model_params = node.get("modelParams")
        if model_params is None:
            model_params = node.get("model_params")
        if isinstance(model_params, dict) and model_params:
            step_extra = step.get("extra")
            if not isinstance(step_extra, dict):
                step_extra = {}
            step_extra["model_params"] = model_params
            step["extra"] = step_extra

        metrics = _node_metrics(node)
        if metrics:
            step["metrics"] = metrics
            if any(k in metrics for k in ("prompt_tokens", "completion_tokens", "cached_tokens", "cost_usd")):
                saw_step_usage = True

        results = _extract_tool_results(node, [c["tool_call_id"] for c in calls])
        add_observation(step, results)

        steps.append(step)
        last_agent_step = step
        if node_id:
            step_by_node[node_id] = step

    if not steps:
        return None

    for idx, step in enumerate(steps, start=1):
        step["step_id"] = idx

    normalized_usage = _normalize_usage(usage)
    if not normalized_usage:
        normalized_usage = _normalize_usage(
            {
                "input_tokens": session.get("usageInput"),
                "output_tokens": session.get("usageOutput"),
                "cost_usd": session.get("costUsd"),
            }
        )
    if not normalized_usage:
        summed = {"prompt": 0, "completion": 0, "cached": 0, "cache_create": 0, "cost": 0.0}
        saw_usage = False
        for node in chain:
            raw_usage = node.get("usage")
            if not isinstance(raw_usage, dict):
                continue
            norm = _normalize_usage(
                {
                    "input_tokens": raw_usage.get("inputTokens", raw_usage.get("input_tokens")),
                    "output_tokens": raw_usage.get("outputTokens", raw_usage.get("output_tokens")),
                    "cache_read_tokens": raw_usage.get("cacheReadTokens", raw_usage.get("cache_read_tokens")),
                    "cache_creation_tokens": raw_usage.get(
                        "cacheCreationTokens", raw_usage.get("cache_creation_tokens")
                    ),
                    "cost_usd": raw_usage.get("costUsd", raw_usage.get("cost_usd")),
                }
            )
            if not norm:
                continue
            saw_usage = True
            for key in ("prompt", "completion", "cached", "cache_create"):
                summed[key] += int(norm.get(key, 0))
            summed["cost"] += float(norm.get("cost", 0.0))
        if saw_usage:
            normalized_usage = {k: v for k, v in summed.items() if v}

    final_metrics: dict[str, Any] = {"total_steps": len(steps)}
    if "prompt" in normalized_usage:
        final_metrics["total_prompt_tokens"] = normalized_usage["prompt"]
    if "completion" in normalized_usage:
        final_metrics["total_completion_tokens"] = normalized_usage["completion"]
    if "cached" in normalized_usage:
        final_metrics["total_cached_tokens"] = normalized_usage["cached"]
    if "cost" in normalized_usage:
        final_metrics["total_cost_usd"] = normalized_usage["cost"]
    if "cache_create" in normalized_usage:
        final_metrics["extra"] = {"cache_creation_tokens": normalized_usage["cache_create"]}

    # Forge sometimes records only aggregate usage. Attribute it once to the
    # final agent step only when no step carries its own usage metrics;
    # otherwise Harbor's per-model aggregation would sum both the per-step
    # usage and the aggregate totals (double counting).
    agent_steps = [s for s in steps if s.get("source") == "agent"]
    if (
        agent_steps
        and not saw_step_usage
        and any(k in normalized_usage for k in ("prompt", "completion", "cached", "cost"))
    ):
        step_metrics = agent_steps[-1].get("metrics")
        if not isinstance(step_metrics, dict):
            step_metrics = {}
            agent_steps[-1]["metrics"] = step_metrics
        if "prompt" in normalized_usage:
            step_metrics["prompt_tokens"] = normalized_usage["prompt"]
        if "completion" in normalized_usage:
            step_metrics["completion_tokens"] = normalized_usage["completion"]
        if "cached" in normalized_usage:
            step_metrics["cached_tokens"] = normalized_usage["cached"]
        if "cost" in normalized_usage:
            step_metrics["cost_usd"] = normalized_usage["cost"]

    sid = session_id or session.get("id") or "forge-session"
    agent: dict[str, Any] = {
        "name": agent_name,
        "version": str(agent_version or "unknown"),
    }
    if model_name:
        agent["model_name"] = model_name

    trajectory: dict[str, Any] = {
        "schema_version": _ATIF_SCHEMA_VERSION,
        "session_id": str(sid),
        "trajectory_id": f"trajectory-{sid}",
        "agent": agent,
        "steps": steps,
        "final_metrics": final_metrics,
    }
    extra: dict[str, Any] = {}
    if session.get("id"):
        extra["forge_session_id"] = session.get("id")
    if session.get("title"):
        extra["forge_title"] = session.get("title")
    if session.get("cwd"):
        extra["forge_cwd"] = session.get("cwd")
    if extra:
        trajectory["extra"] = extra
    return trajectory


def write_trajectory(path: Path, trajectory: dict[str, Any]) -> Path:
    """Atomically write an ATIF trajectory JSON document."""
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    tmp = path.with_name(f"{path.name}.tmp")
    tmp.write_text(json.dumps(trajectory, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    tmp.replace(path)
    return path


class ForgeAgent(BaseInstalledAgent):
    """Harbor adapter that installs and runs the Forge Go CLI inside task containers."""

    capabilities = AgentCapabilities(atif=True)

    def __init__(
        self,
        logs_dir: Path,
        binary_path: str | None = None,
        provider: str | None = None,
        base_url: str | None = None,
        rewrite_localhost: bool | str = True,
        max_turns: int | str = _DEFAULT_MAX_TURNS,
        agent_timeout_sec: int | float | str | None = None,
        thinking: str = "medium",
        run_code: bool | str = False,
        defer_tools: bool | str = False,
        tool_profile: str | None = _DEFAULT_TOOL_PROFILE,
        sandbox: bool | str = False,
        sandbox_network: bool | str = True,
        expected_version: str | None = None,
        expected_commit: str | None = None,
        allow_dirty_binary: bool | str | None = None,
        verify: str | None = None,
        **kwargs: Any,
    ):
        super().__init__(logs_dir=logs_dir, **kwargs)
        self._binary_path = Path(binary_path).expanduser() if binary_path else None
        self._explicit_provider = provider
        self._explicit_base_url = base_url
        self._rewrite_localhost = _coerce_bool(rewrite_localhost, default=True)
        self._max_turns = _coerce_int(max_turns, default=_DEFAULT_MAX_TURNS)
        raw_agent_timeout = agent_timeout_sec
        if raw_agent_timeout is None or (
            isinstance(raw_agent_timeout, str) and not raw_agent_timeout.strip()
        ):
            raw_agent_timeout = os.environ.get("FORGE_AGENT_TIMEOUT_SEC", "")
        self._agent_timeout_sec = raw_agent_timeout
        self._turn_time_budget_sec = resolve_turn_time_budget_sec(raw_agent_timeout)
        self._thinking = (thinking or "medium").strip().lower()
        self._run_code = _coerce_bool(run_code, default=False)
        self._defer_tools = _coerce_bool(defer_tools, default=False)
        profile = str(tool_profile or _DEFAULT_TOOL_PROFILE).strip().lower()
        if profile not in _VALID_TOOL_PROFILES:
            raise ValueError(
                f"Invalid tool_profile: {tool_profile!r}; expected one of "
                f"{sorted(_VALID_TOOL_PROFILES)}"
            )
        self._tool_profile = profile
        self._sandbox = _coerce_bool(sandbox, default=False)
        self._sandbox_network = _coerce_bool(sandbox_network, default=True)
        raw_expected_version = expected_version or os.environ.get("FORGE_EXPECTED_VERSION", "")
        self._expected_version = str(raw_expected_version).strip() or None
        raw_expected_commit = expected_commit or os.environ.get("FORGE_EXPECTED_COMMIT", "")
        self._expected_commit = str(raw_expected_commit).strip() or None
        raw_allow_dirty = (
            allow_dirty_binary
            if allow_dirty_binary not in (None, "")
            else os.environ.get("FORGE_ALLOW_DIRTY_BINARY", False)
        )
        self._allow_dirty_binary = _coerce_bool(raw_allow_dirty, default=False)
        raw_verify = (
            verify if verify not in (None, "") else os.environ.get("FORGE_VERIFY", "")
        )
        self._verify = _coerce_verify_mode(raw_verify)
        self._forge_version = "unknown"

    @staticmethod
    def name() -> str:
        return "forge"

    def version(self) -> str | None:
        return getattr(self, "_forge_version", None) or "unknown"

    def _resolve_local_binary(self, arch: str) -> Path:
        if self._binary_path is not None:
            cand = self._binary_path
        else:
            env_bin = os.environ.get("FORGE_LINUX_BIN", "").strip()
            cand = (
                Path(env_bin).expanduser()
                if env_bin
                else _REPO_ROOT / "bin" / f"forge-linux-{arch}"
            )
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
        validate_forge_binary_identity(
            local_bin,
            expected_version=self._expected_version,
            expected_commit=self._expected_commit,
            allow_dirty=self._allow_dirty_binary,
        )

        await environment.upload_file(local_bin, "/usr/local/bin/forge")
        await self.exec_as_root(environment, "chmod 0755 /usr/local/bin/forge")
        version_res = await self.exec_as_agent(environment, "/usr/local/bin/forge --version")
        self._forge_version = validate_forge_version_output(
            getattr(version_res, "stdout", None),
            expected_version=self._expected_version,
        )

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
            "--tool-profile",
            self._tool_profile,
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

    def effective_turn_time_budget_sec(self, environment: Any = None) -> int | None:
        """Prefer the Harbor task/environment timeout over --agent-timeout-sec/env."""
        task_timeout = resolve_task_agent_timeout(environment)
        if task_timeout is not None:
            return resolve_turn_time_budget_sec(task_timeout)
        return self._turn_time_budget_sec

    def build_container_env(
        self,
        host_env: dict[str, str] | None = None,
        *,
        environment: Any = None,
    ) -> dict[str, str]:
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
            "FORGE_SANDBOX": "1" if self._sandbox else "0",
        }
        budget = self.effective_turn_time_budget_sec(environment)
        if budget is not None:
            container_env["FORGE_TURN_TIME_BUDGET_SEC"] = str(budget)
        shell_persist = str(env_map.get("FORGE_SHELL_PERSIST") or "").strip()
        if shell_persist:
            container_env["FORGE_SHELL_PERSIST"] = shell_persist
        for key in _FORWARDED_FORGE_ENV_VARS:
            value = str(env_map.get(key) or "").strip()
            if value:
                container_env[key] = value
        verify_mode = self._verify or _coerce_verify_mode(env_map.get("FORGE_VERIFY"))
        if verify_mode:
            container_env["FORGE_VERIFY"] = verify_mode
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

    def _load_usage(self) -> dict[str, Any] | None:
        usage_file = self.logs_dir / "forge-usage.json"
        if not usage_file.is_file():
            return None
        try:
            data = json.loads(usage_file.read_text(encoding="utf-8"))
        except (OSError, UnicodeDecodeError, json.JSONDecodeError):
            return None
        return data if isinstance(data, dict) else None

    def populate_context_post_run(self, context: AgentContext) -> None:
        data = self._load_usage()
        if data is None:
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

    async def _export_trajectory(self, environment: BaseEnvironment) -> None:
        """Download the Forge session and export Harbor-standard ATIF trajectory.json."""
        try:
            with tempfile.TemporaryDirectory(prefix="harbor-forge-session-") as tmp_dir:
                tmp_home = Path(tmp_dir) / "forge-home"
                tmp_home.mkdir(parents=True, exist_ok=True)
                await environment.download_dir("/tmp/forge-home", tmp_home)
                session_path = find_latest_forge_session(tmp_home)
                if session_path is None:
                    return
                session = load_forge_session(session_path)
                if not session:
                    return
                trajectory = forge_session_to_atif(
                    session,
                    self._load_usage(),
                    model_name=self.model_name,
                    agent_version=self._forge_version,
                )
                if trajectory is None:
                    return
                write_trajectory(self.logs_dir / "trajectory.json", trajectory)
        except Exception as exc:  # export must never mask the trial outcome
            logger.warning("Forge ATIF trajectory export failed: %s", exc)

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
                env=self.build_container_env(environment=environment),
            )
        finally:
            self.populate_context_post_run(context)
            await self._export_trajectory(environment)
