#!/usr/bin/env python3
"""Cluster Harbor evaluation failures into actionable categories.

Reads one or more Harbor job directories (e.g. ``jobs/2026-12-15__14-50-42``)
and inspects each trial's ``result.json``, ``exception.txt``, ``agent/forge.log``
and ``agent/forge-usage.json``. It classifies every trial into a small set of
categories (max turns, stream interruption, runtime timeout, verifier timeout,
verifier failure, environment error, other/passed), aggregates tokens/cost and
writes JSON + Markdown reports.

Optional ``--llm-judge`` sends only the compact failure summary to an
OpenAI-compatible chat completions endpoint for a second-opinion root cause.
The hook is injectable from tests via ``judge_failure(record, judge_fn)``.
"""

from __future__ import annotations

import argparse
import json
import math
import os
import re
import sys
import urllib.error
import urllib.request
from pathlib import Path
from typing import Any, Callable, Iterable

CATEGORIES = (
    "passed",
    "max_turns_exceeded",
    "stream_interrupted",
    "runtime_timeout",
    "verifier_timeout",
    "infra_verifier_error",
    "verifier_failed",
    "environment_error",
    "other",
)

CATEGORY_LABELS = {
    "passed": "PASS",
    "max_turns_exceeded": "撞 max_turns 上限",
    "stream_interrupted": "流式中断 / 流式错误",
    "runtime_timeout": "运行超时 / 环境启动超时",
    "verifier_timeout": "验证超时",
    "infra_verifier_error": "Verifier 基建故障 / 上游 apt 404 或依赖缺失",
    "verifier_failed": "正常退出但 Verifier 未过",
    "environment_error": "环境 / Docker 错误",
    "other": "其他 / 未知",
}

_MAX_TURNS_RE = re.compile(
    r"max[\s_-]*turns?\s*(?:exceeded|limit|reached)|maximum number of turns|turn budget",
    re.IGNORECASE,
)
_STREAM_RE = re.compile(
    r"(?:stream(?:ing)?\b[^\n]{0,80}(?:error|fail|truncat|interrupt|closed|reset|timeout|without content))"
    r"|(?:without content or tool calls)"
    r"|(?:unexpected\s+EOF)"
    r"|(?:ECONNRESET|connection reset by peer|broken pipe)"
    r"|(?:stream truncated)",
    re.IGNORECASE,
)
_TIMEOUT_TYPE_RE = re.compile(
    r"(?:AgentTimeoutError|AgentSetupTimeoutError|EnvironmentStartTimeoutError|EnvironmentBuildTimeoutError"
    r"|VerifierTimeoutError|SetupTimeoutError)",
    re.IGNORECASE,
)
_ENV_ERROR_RE = re.compile(
    r"(?:docker compose command failed|docker daemon|no space left on device|environment build|"
    r"cannot connect to the docker|could not start container|image pull)",
    re.IGNORECASE,
)

_VERIFIER_INFRA_PATTERNS: tuple[tuple[str, re.Pattern[str]], ...] = (
    (
        "apt_get_404",
        re.compile(r"Failed to fetch\s+https?://\S+.*\b404\b|\b404\s+Not Found\s*\[IP:", re.IGNORECASE),
    ),
    (
        "failed_to_fetch",
        re.compile(r"\b(?:E:\s*)?Failed to fetch\s+https?://\S+", re.IGNORECASE),
    ),
    ("apt_unable_fetch", re.compile(r"Unable to fetch some archives", re.IGNORECASE)),
    ("verifier_curl_missing", re.compile(r"\bcurl:\s*(?:command not found|not found)", re.IGNORECASE)),
    ("verifier_uvx_missing", re.compile(r"\buvx:\s*(?:command not found|not found)", re.IGNORECASE)),
    (
        "verifier_uv_env_missing",
        re.compile(r"/\.local/bin/env:\s*No such file or directory", re.IGNORECASE),
    ),
)

MAX_LOG_SCAN_BYTES = 512 * 1024
MAX_VERIFIER_SCAN_BYTES = 512 * 1024
MAX_EXCERPT_CHARS = 600
MAX_VERIFIER_TAIL_CHARS = 1500

_MUTATING_TOOLS = {
    "write_file",
    "edit_file",
    "multi_edit",
    "apply_patch",
    "lsp_rename",
    "lsp_code_action",
}
_TEST_CMD_RE = re.compile(
    r"\b(?:go\s+test|pytest|python3?\s+-m\s+(?:unittest|pytest)|unittest|"
    r"npm\s+(?:run\s+)?test|cargo\s+test|make\s+test|node\s+--test|vitest|jest)\b",
    re.IGNORECASE,
)


def summarize_atif_trajectory(trial_dir: Path) -> dict[str, Any]:
    """Summarize real ATIF trajectory (``agent/trajectory.json``) for one trial.

    Falls back to ``agent/forge.log`` ``[tool]`` lines when no ATIF is present
    (older runs) so ``empty_change`` detection still has a signal source.
    """
    summary: dict[str, Any] = {
        "present": False,
        "source": "",
        "steps": 0,
        "tool_calls": 0,
        "tool_errors": 0,
        "mutating_calls": 0,
        "test_runs": 0,
        "duplicate_calls": 0,
        "tool_names": [],
    }
    data = _read_json(trial_dir / "agent" / "trajectory.json")
    if isinstance(data, dict) and isinstance(data.get("steps"), list):
        steps = data["steps"]
        summary["present"] = True
        summary["source"] = "atif"
        summary["steps"] = len(steps)
        names: list[str] = []
        sig_counts: dict[str, int] = {}
        for step in steps:
            if not isinstance(step, dict):
                continue
            calls = step.get("tool_calls")
            if isinstance(calls, list):
                for call in calls:
                    if not isinstance(call, dict):
                        continue
                    name = str(call.get("function_name") or call.get("name") or "")
                    args = call.get("arguments")
                    if name:
                        names.append(name)
                        if name in _MUTATING_TOOLS:
                            summary["mutating_calls"] += 1
                    if name == "bash":
                        command = args
                        if isinstance(args, str):
                            try:
                                parsed = json.loads(args)
                                command = parsed.get("command") if isinstance(parsed, dict) else args
                            except json.JSONDecodeError:
                                command = args
                        elif isinstance(args, dict):
                            command = args.get("command")
                        if isinstance(command, str) and _TEST_CMD_RE.search(command):
                            summary["test_runs"] += 1
                    try:
                        sig = f"{name}|{json.dumps(args, sort_keys=True, ensure_ascii=False)}"
                    except (TypeError, ValueError):
                        sig = f"{name}|{args!r}"
                    sig_counts[sig] = sig_counts.get(sig, 0) + 1
            observation = step.get("observation")
            if isinstance(observation, dict):
                results = observation.get("results")
                if isinstance(results, list):
                    for res in results:
                        if not isinstance(res, dict):
                            continue
                        extra = res.get("extra") if isinstance(res.get("extra"), dict) else {}
                        if (
                            extra.get("is_error") is True
                            or extra.get("error_code")
                            or res.get("is_error") is True
                        ):
                            summary["tool_errors"] += 1
        summary["tool_calls"] = len(names)
        summary["tool_names"] = names
        summary["duplicate_calls"] = sum(c - 1 for c in sig_counts.values() if c > 1)
        return summary

    log_text = _read_text(trial_dir / "agent" / "forge.log", limit=MAX_LOG_SCAN_BYTES)
    names = [
        ln.strip()[len("[tool]") :].strip()
        for ln in log_text.splitlines()
        if ln.strip().startswith("[tool]")
    ]
    names = [n for n in names if n]
    if names:
        summary.update(
            {
                "present": True,
                "source": "log",
                "tool_calls": len(names),
                "tool_names": names,
                "mutating_calls": sum(1 for n in names if n in _MUTATING_TOOLS),
            }
        )
    return summary


def _read_text(path: Path, limit: int | None = None) -> str:
    try:
        data = path.read_bytes()
    except OSError:
        return ""
    if limit is not None and len(data) > limit:
        data = data[-limit:]
    return data.decode("utf-8", errors="replace")


def _read_text_bounded(path: Path, limit: int) -> str:
    """Read a file keeping the head and tail when it exceeds ``limit`` bytes.

    Verifier setup noise (apt-get/curl/uvx failures) happens at the start of
    ``verifier/test-stdout.txt`` while pytest failures land at the end, so a
    tail-only slice would miss either half.
    """
    try:
        data = path.read_bytes()
    except OSError:
        return ""
    if len(data) <= limit:
        return data.decode("utf-8", errors="replace")
    half = limit // 2
    head = data[:half].decode("utf-8", errors="replace")
    tail = data[-half:].decode("utf-8", errors="replace")
    return f"{head}\n...\n{tail}"


def detect_verifier_infra_error(text: str) -> dict[str, Any]:
    """Detect upstream verifier infrastructure failures in verifier stdout.

    Matches apt-get mirror 404s / ``Failed to fetch`` and missing verifier
    prerequisites (``curl``/``uvx``/uv env bootstrap). Deliberately narrow so
    application-level "HTTP 404" assertions stay ``verifier_failed``.
    """
    if not text:
        return {"signals": [], "evidence": []}
    signals: list[str] = []
    evidence: list[str] = []
    lines = text.splitlines()
    for idx, raw in enumerate(lines):
        line = raw.strip()
        if not line:
            continue
        matched = False
        for name, pattern in _VERIFIER_INFRA_PATTERNS:
            if pattern.search(line):
                matched = True
                if name not in signals:
                    signals.append(name)
        if "404" in line and "Not Found" in line and idx > 0:
            prev = lines[idx - 1].strip()
            if prev.startswith(("Err:", "E:")):
                matched = True
                if "apt_get_404" not in signals:
                    signals.append("apt_get_404")
                if len(evidence) < 5 and prev[:MAX_EXCERPT_CHARS] not in evidence:
                    evidence.append(prev[:MAX_EXCERPT_CHARS])
        if matched and len(evidence) < 5:
            excerpt = line[:MAX_EXCERPT_CHARS]
            if excerpt not in evidence:
                evidence.append(excerpt)
    return {"signals": signals, "evidence": evidence}


def _read_json(path: Path) -> Any:
    try:
        return json.loads(path.read_text(encoding="utf-8"))
    except (OSError, UnicodeDecodeError, json.JSONDecodeError):
        return None


def _coerce_float(value: Any) -> float | None:
    if value is None or isinstance(value, bool):
        return None
    if isinstance(value, (int, float)):
        return float(value)
    try:
        return float(str(value))
    except (TypeError, ValueError):
        return None


def _coerce_int(value: Any) -> int:
    if value is None or isinstance(value, bool):
        return 0
    if isinstance(value, (int, float)):
        return int(value)
    try:
        return int(float(str(value)))
    except (TypeError, ValueError):
        return 0


def _extract_reward(result: dict[str, Any]) -> float | None:
    verifier = result.get("verifier_result")
    if isinstance(verifier, dict):
        rewards = verifier.get("rewards")
        if isinstance(rewards, dict):
            for key in ("reward", "score"):
                if key in rewards:
                    value = _coerce_float(rewards[key])
                    if value is not None:
                        return value
        elif rewards is not None:
            value = _coerce_float(rewards)
            if value is not None:
                return value
    for key in ("reward", "score"):
        if key in result:
            value = _coerce_float(result[key])
            if value is not None:
                return value
    return None


def _extract_duration_sec(result: dict[str, Any]) -> float | None:
    def parse(ts: Any) -> float | None:
        if not isinstance(ts, str) or not ts:
            return None
        from datetime import datetime

        try:
            return datetime.fromisoformat(ts.replace("Z", "+00:00")).timestamp()
        except ValueError:
            return None

    exec_info = result.get("agent_execution")
    if isinstance(exec_info, dict):
        start, end = parse(exec_info.get("started_at")), parse(exec_info.get("finished_at"))
        if start is not None and end is not None and end >= start:
            return round(end - start, 1)
    start, end = parse(result.get("started_at")), parse(result.get("finished_at"))
    if start is not None and end is not None and end >= start:
        return round(end - start, 1)
    return None


def _find_trial_dirs(job_dir: Path) -> list[Path]:
    """Return complete trial directories; directories without result.json are skipped."""
    trials: list[Path] = []
    if not job_dir.is_dir():
        return trials
    for child in sorted(job_dir.iterdir()):
        if not child.is_dir() or child.name.startswith("."):
            continue
        if (child / "result.json").is_file():
            trials.append(child)
    return trials


def find_incomplete_trial_dirs(job_dir: Path) -> list[Path]:
    """Return trial-like directories missing result.json (crashed/interrupted runs).

    They are reported separately and excluded from the pass@1 denominator.
    """
    incomplete: list[Path] = []
    if not job_dir.is_dir():
        return incomplete
    for child in sorted(job_dir.iterdir()):
        if not child.is_dir() or child.name.startswith("."):
            continue
        if (child / "result.json").is_file():
            continue
        if (child / "exception.txt").is_file() or (child / "agent").is_dir():
            incomplete.append(child)
    return incomplete


_EXCEPTION_LINE_RE = re.compile(
    r"^(?P<type>[A-Za-z_][\w.]*(?:Error|Exception|Timeout|Interrupt|Exit|Failed|Warning))"
    r"(?::\s*(?P<message>.*))?$"
)


def parse_exception_text(exception_text: str) -> tuple[str, str]:
    """Extract (exception_type, message) from a Harbor exception.txt traceback.

    Python tracebacks end with the raised exception at column 0 (often module
    qualified, e.g. ``harbor.trial.errors.AgentTimeoutError: ...``). Traceback
    headers and chained-exception lines are skipped so the real exception type
    is reported instead of the literal ``Traceback (most recent call last)``.
    """
    raw_lines = [ln.rstrip() for ln in (exception_text or "").splitlines() if ln.strip()]
    for line in reversed(raw_lines):
        if line[0].isspace():
            continue
        if line.startswith(
            (
                "Traceback (most recent call last)",
                "During handling of the above exception",
                "The above exception was the direct cause",
            )
        ):
            continue
        match = _EXCEPTION_LINE_RE.match(line.strip())
        if match:
            etype = match.group("type").split(".")[-1]
            message = (match.group("message") or "").strip()
            return etype, message[:MAX_EXCERPT_CHARS]
    for line in raw_lines:
        stripped = line.strip()
        if stripped.startswith(("Traceback (most recent call last)", "File ", "...", "^")):
            continue
        return "", stripped[:MAX_EXCERPT_CHARS]
    return "", (raw_lines[0].strip()[:MAX_EXCERPT_CHARS] if raw_lines else "")


def _is_job_dir(path: Path) -> bool:
    data = _read_json(path / "result.json")
    return isinstance(data, dict) and (
        "stats" in data or "n_total_trials" in data or "trial_dirs" in data
    )


def find_job_dirs(jobs_dir: Path | str) -> list[Path]:
    """Return Harbor job directories under ``jobs_dir`` (or the directory itself)."""
    root = Path(jobs_dir)
    if not root.is_dir():
        return []
    children = [
        child
        for child in sorted(root.iterdir())
        if child.is_dir() and not child.name.startswith(".")
    ]
    job_children = [child for child in children if _is_job_dir(child)]
    if job_children:
        return job_children
    if _is_job_dir(root):
        return [root]
    if (root / "result.json").is_file() or _find_trial_dirs(root):
        return [root]
    return []


def _error_lines(log_text: str) -> list[str]:
    lines: list[str] = []
    for line in log_text.splitlines():
        stripped = line.strip()
        if stripped.startswith("[error]") or stripped.lower().startswith("error:"):
            lines.append(stripped[:MAX_EXCERPT_CHARS])
    return lines


def extract_trial(trial_dir: Path, job_dir: Path | None = None) -> dict[str, Any]:
    """Read everything needed to classify a single Harbor trial directory."""
    result = _read_json(trial_dir / "result.json")
    if not isinstance(result, dict):
        result = {}
    exception_info = result.get("exception_info")
    if not isinstance(exception_info, dict):
        exception_info = {}
    exception_text = _read_text(trial_dir / "exception.txt", limit=64 * 1024)
    exception_type = str(exception_info.get("exception_type") or "")
    exception_message = str(exception_info.get("exception_message") or "")
    if not exception_type and not exception_message and exception_text.strip():
        exception_type, exception_message = parse_exception_text(exception_text)

    usage = _read_json(trial_dir / "agent" / "forge-usage.json")
    if not isinstance(usage, dict):
        usage = {}

    log_text = _read_text(trial_dir / "agent" / "forge.log", limit=MAX_LOG_SCAN_BYTES)
    tool_lines = [ln for ln in log_text.splitlines() if ln.strip().startswith("[tool]")]
    error_lines = _error_lines(log_text)
    log_tail = "\n".join(log_text.splitlines()[-8:])[:MAX_EXCERPT_CHARS]

    agent_result = result.get("agent_result")
    if not isinstance(agent_result, dict):
        agent_result = {}

    task_name = str(result.get("task_name") or trial_dir.name.split("__", 1)[0])
    trial_name = str(result.get("trial_name") or trial_dir.name)

    input_tokens = _coerce_int(usage.get("input_tokens")) or _coerce_int(
        agent_result.get("n_input_tokens")
    )
    output_tokens = _coerce_int(usage.get("output_tokens")) or _coerce_int(
        agent_result.get("n_output_tokens")
    )
    cache_tokens = _coerce_int(usage.get("cache_read_tokens")) + _coerce_int(
        usage.get("cache_creation_tokens")
    )
    if not cache_tokens:
        cache_tokens = _coerce_int(agent_result.get("n_cache_tokens"))
    cost_usd = _coerce_float(usage.get("cost_usd"))
    if cost_usd is None:
        cost_usd = _coerce_float(agent_result.get("cost_usd"))

    reward = _extract_reward(result)
    verifier_stdout = _read_text_bounded(
        trial_dir / "verifier" / "test-stdout.txt", MAX_VERIFIER_SCAN_BYTES
    )
    if not verifier_stdout:
        verifier_stdout = _read_text_bounded(
            trial_dir / "verifier" / "stdout.txt", MAX_VERIFIER_SCAN_BYTES
        )
    verifier_infra = detect_verifier_infra_error(verifier_stdout)
    trajectory = summarize_atif_trajectory(trial_dir)
    verifier_tail = verifier_stdout.strip()[-MAX_VERIFIER_TAIL_CHARS:] if verifier_stdout else ""

    return {
        "job": job_dir.name if job_dir is not None else "",
        "job_dir": str(job_dir) if job_dir is not None else "",
        "trial": trial_name,
        "trial_dir": str(trial_dir),
        "task": task_name,
        "reward": reward,
        "exception_type": exception_type,
        "exception_message": exception_message[:MAX_EXCERPT_CHARS],
        "usage_error": str(usage.get("error") or ""),
        "log_error_lines": error_lines[-5:],
        "log_excerpt": log_tail,
        "tool_calls_logged": len(tool_lines),
        "input_tokens": input_tokens,
        "output_tokens": output_tokens,
        "cache_tokens": cache_tokens,
        "cost_usd": cost_usd or 0.0,
        "duration_sec": _extract_duration_sec(result),
        "has_result": bool(result),
        "has_exception_txt": bool(exception_text.strip()),
        "verifier_infra": verifier_infra,
        "verifier_stdout_tail": verifier_tail,
        "trajectory": trajectory,
    }


def classify_verifier_failed(record: dict[str, Any]) -> tuple[str, str]:
    """Sub-classify a ``verifier_failed`` trial using the real ATIF trajectory.

    Returns one of ``missed_edge`` / ``wrong_tool`` / ``wrong_approach`` /
    ``empty_change`` / ``unknown`` plus a short evidence string.
    """
    trajectory = record.get("trajectory")
    if not isinstance(trajectory, dict) or not trajectory.get("present"):
        return "unknown", "no ATIF trajectory available"
    mutating = _coerce_int(trajectory.get("mutating_calls"))
    if mutating == 0:
        return "empty_change", "trajectory has no mutating tool call"
    tool_errors = _coerce_int(trajectory.get("tool_errors"))
    duplicates = _coerce_int(trajectory.get("duplicate_calls"))
    if tool_errors > 0:
        return "wrong_tool", f"{tool_errors} tool error(s) recorded in trajectory"
    if duplicates >= 3:
        return "wrong_tool", f"{duplicates} repeated tool call(s) in trajectory"
    test_runs = _coerce_int(trajectory.get("test_runs"))
    if test_runs > 0:
        return "missed_edge", "agent ran tests/verification but verifier still failed"
    return "wrong_approach", "edits made without running verification tests"


def classify_trial(record: dict[str, Any]) -> tuple[str, list[str], str]:
    """Return (category, signals, reason) for a trial record.

    Signals are collected regardless of outcome so that a PASS that hit
    ``max_turns`` is still visible to the report.
    """
    signals: list[str] = []
    reward = record.get("reward")
    exception_type = str(record.get("exception_type") or "")
    exception_message = str(record.get("exception_message") or "")
    usage_error = str(record.get("usage_error") or "")
    log_errors = list(record.get("log_error_lines") or [])
    combined_error = "\n".join([usage_error, exception_message, *log_errors])
    log_excerpt = str(record.get("log_excerpt") or "")

    max_turns = bool(_MAX_TURNS_RE.search(combined_error))
    if max_turns:
        signals.append("max_turns")
    if _STREAM_RE.search(combined_error) or _STREAM_RE.search(log_excerpt):
        signals.append("stream_error")
    if exception_type and _TIMEOUT_TYPE_RE.search(exception_type):
        signals.append(exception_type)

    if reward is not None and reward >= 1.0:
        return "passed", signals, "verifier reward >= 1"

    if "VerifierTimeoutError" in exception_type or re.search(
        r"verifier\b[^\n]{0,40}timed out|verifier timeout", exception_message, re.IGNORECASE
    ):
        return "verifier_timeout", signals, exception_message or exception_type

    if exception_type in {
        "AgentTimeoutError",
        "AgentSetupTimeoutError",
        "EnvironmentStartTimeoutError",
        "EnvironmentBuildTimeoutError",
        "SetupTimeoutError",
    } or re.search(
        r"(?:agent|environment|setup)\b[^\n]{0,60}timed out", exception_message, re.IGNORECASE
    ):
        reason = exception_message or exception_type
        if exception_type == "EnvironmentStartTimeoutError":
            signals.append("environment_start_timeout")
        return "runtime_timeout", signals, reason

    if max_turns:
        reason = usage_error or next(
            (ln for ln in log_errors if _MAX_TURNS_RE.search(ln)),
            exception_message or "max turns exceeded",
        )
        return "max_turns_exceeded", signals, reason

    if "stream_error" in signals:
        reason = usage_error or next(
            (ln for ln in log_errors if _STREAM_RE.search(ln)),
            exception_message or "stream error",
        )
        return "stream_interrupted", signals, reason

    if exception_type and _ENV_ERROR_RE.search(
        exception_message + "\n" + exception_type
    ) or (not exception_type and _ENV_ERROR_RE.search(exception_message)):
        return "environment_error", signals, exception_message or exception_type

    verifier_infra = record.get("verifier_infra")
    if not isinstance(verifier_infra, dict):
        verifier_infra = detect_verifier_infra_error(str(record.get("verifier_stdout") or ""))
    infra_signals = [
        str(sig) for sig in (verifier_infra.get("signals") or []) if str(sig).strip()
    ]
    infra_evidence = [
        str(line) for line in (verifier_infra.get("evidence") or []) if str(line).strip()
    ]
    for sig in infra_signals:
        if sig not in signals:
            signals.append(sig)

    if infra_signals and not exception_type and (reward is None or reward < 1.0):
        reason = ""
        for needle in ("Failed to fetch", "command not found", "Unable to fetch"):
            reason = next((line for line in infra_evidence if needle in line), "")
            if reason:
                break
        if not reason:
            reason = infra_evidence[0] if infra_evidence else (
                "verifier infrastructure failure: " + ", ".join(infra_signals)
            )
        return "infra_verifier_error", signals, reason

    if not exception_type and reward is not None and reward == 0.0:
        return "verifier_failed", signals, "agent exited normally; verifier returned 0"

    if exception_type in {"NonZeroAgentExitCodeError", "AgentError"} and not combined_error.strip():
        return "other", signals, exception_type

    if exception_type:
        return "other", signals, f"{exception_type}: {exception_message}".strip(": ")

    if reward is None:
        return "other", signals, "no reward recorded and no exception"

    return "verifier_failed", signals, f"reward={reward}"


def classify_record(record: dict[str, Any]) -> dict[str, Any]:
    category, signals, reason = classify_trial(record)
    enriched = dict(record)
    enriched["category"] = category
    enriched["signals"] = signals
    enriched["reason"] = reason
    if category == "verifier_failed":
        subcategory, detail = classify_verifier_failed(enriched)
        enriched["verifier_subcategory"] = subcategory
        enriched["verifier_detail"] = detail
    return enriched


def collect_records(jobs_dirs: Iterable[Path | str]) -> tuple[list[dict[str, Any]], list[str]]:
    """Collect classified trial records across one or more job directories."""
    records: list[dict[str, Any]] = []
    job_paths: list[str] = []
    for raw in jobs_dirs:
        for job_dir in find_job_dirs(raw):
            job_paths.append(str(job_dir))
            for trial_dir in _find_trial_dirs(job_dir):
                records.append(classify_record(extract_trial(trial_dir, job_dir)))
    return records, job_paths


def summarize(
    records: list[dict[str, Any]],
    job_paths: list[str] | None = None,
    incomplete_dirs: Iterable[str] | None = None,
) -> dict[str, Any]:
    total = len(records)
    passed = sum(1 for r in records if r["category"] == "passed")
    scored = sum(1 for r in records if r.get("reward") is not None)
    by_category: dict[str, dict[str, Any]] = {
        name: {"count": 0, "tasks": [], "trials": []} for name in CATEGORIES
    }
    for record in records:
        bucket = by_category.setdefault(
            record["category"], {"count": 0, "tasks": [], "trials": []}
        )
        bucket["count"] += 1
        if record["task"] not in bucket["tasks"]:
            bucket["tasks"].append(record["task"])
        bucket["trials"].append(record["trial"])

    failures = [r for r in records if r["category"] != "passed"]
    incomplete = sorted(str(d) for d in (incomplete_dirs or []))
    by_task: dict[str, dict[str, Any]] = {}
    for record in records:
        entry = by_task.setdefault(
            record["task"], {"samples": 0, "passed": 0, "trials": []}
        )
        entry["samples"] += 1
        if record["category"] == "passed":
            entry["passed"] += 1
        entry["trials"].append(record["trial"])
    max_samples = max((v["samples"] for v in by_task.values()), default=0)
    pass_at_k: dict[str, float] = {}
    pass_pow_k: dict[str, float] = {}
    for k in range(1, max_samples + 1):
        considered = [v for v in by_task.values() if v["samples"] >= k]
        if not considered:
            continue
        at_k = 0.0
        pow_k = 0.0
        for entry in considered:
            n, c = entry["samples"], entry["passed"]
            at_k += 1.0 - math.comb(n - c, k) / math.comb(n, k)
            pow_k += math.comb(c, k) / math.comb(n, k)
        pass_at_k[str(k)] = round(100.0 * at_k / len(considered), 1)
        pass_pow_k[str(k)] = round(100.0 * pow_k / len(considered), 1)
    return {
        "schema_version": 1,
        "jobs": job_paths or [],
        "incomplete_dirs": {"count": len(incomplete), "dirs": incomplete},
        "totals": {
            "trials": total,
            "passed": passed,
            "failed": total - passed,
            "scored": scored,
            "pass_at_1": round(100.0 * passed / total, 1) if total else 0.0,
            "scored_pass_rate": round(100.0 * passed / scored, 1) if scored else 0.0,
            "input_tokens": sum(r["input_tokens"] for r in records),
            "output_tokens": sum(r["output_tokens"] for r in records),
            "cache_tokens": sum(r["cache_tokens"] for r in records),
            "cost_usd": round(sum(r["cost_usd"] for r in records), 4),
        },
        "categories": {
            name: data for name, data in by_category.items() if data["count"] or name == "passed"
        },
        "multi_sample": {
            "max_samples": max_samples,
            "tasks": by_task,
            "pass_at_k": pass_at_k,
            "pass_pow_k": pass_pow_k,
        },
        "pass_with_max_turns": [
            r["task"]
            for r in records
            if r["category"] == "passed" and "max_turns" in r.get("signals", [])
        ],
        "failures": failures,
        "trials": records,
    }


def _md_escape(text: Any) -> str:
    return str(text).replace("|", "\\|").replace("\n", " ")[:MAX_EXCERPT_CHARS]


def render_markdown(report: dict[str, Any]) -> str:
    totals = report["totals"]
    lines: list[str] = []
    lines.append("# Harbor 失败归因聚类报告")
    lines.append("")
    lines.append(f"- 任务轮次：{totals['trials']}，通过：{totals['passed']}，失败：{totals['failed']}")
    incomplete = report.get("incomplete_dirs") or {}
    if incomplete.get("count"):
        lines.append(
            f"- 已跳过不完整 trial 目录（缺少 result.json，不计入 Pass@1 分母）：{incomplete['count']}"
        )
    lines.append(
        f"- Pass@1：{totals['pass_at_1']}%（有分样本通过率 {totals['scored_pass_rate']}%，"
        f"计分样本 {totals['scored']}）"
    )
    lines.append(
        f"- Tokens：输入 {totals['input_tokens']:,} / 输出 {totals['output_tokens']:,} / "
        f"缓存 {totals['cache_tokens']:,}；费用 ${totals['cost_usd']:.4f}"
    )
    if report.get("pass_with_max_turns"):
        lines.append(
            "- 带伤 PASS（触发 max_turns 仍通过）："
            + "、".join(f"`{t}`" for t in report["pass_with_max_turns"])
        )
    multi = report.get("multi_sample") or {}
    if int(multi.get("max_samples") or 0) >= 2:
        tasks = multi.get("tasks") or {}
        lines.append("")
        lines.append("## 多采样 Pass@k / Pass^k")
        lines.append("")
        lines.append("| k | 计入任务数 | Pass@k | Pass^k |")
        lines.append("| ---: | ---: | ---: | ---: |")
        for k in sorted((multi.get("pass_at_k") or {}), key=int):
            considered = sum(
                1 for v in tasks.values() if int(v.get("samples") or 0) >= int(k)
            )
            lines.append(
                f"| {k} | {considered} | {multi['pass_at_k'][k]}% | "
                f"{(multi.get('pass_pow_k') or {}).get(k, 0.0)}% |"
            )
        lines.append("")
        lines.append("| 任务 | 采样数 | 通过数 |")
        lines.append("| --- | ---: | ---: |")
        for task in sorted(tasks):
            v = tasks[task]
            lines.append(f"| `{task}` | {v['samples']} | {v['passed']} |")
    lines.append("")
    lines.append("## 失败分类")
    lines.append("")
    lines.append("| 分类 | 数量 | 题目 |")
    lines.append("| --- | ---: | --- |")
    for name in CATEGORIES:
        data = report["categories"].get(name)
        if not data or (name == "passed" and not data["count"]):
            continue
        if name == "passed":
            continue
        label = CATEGORY_LABELS.get(name, name)
        tasks = "、".join(f"`{t}`" for t in data["tasks"]) or "-"
        lines.append(f"| `{name}`（{label}） | {data['count']} | {tasks} |")
    lines.append("")
    lines.append("## 失败明细")
    lines.append("")
    lines.append("| 任务 | 分类 | 细分 | 触发信号 | 原因 | Tokens(in/out) | 费用 | 耗时(s) |")
    lines.append("| --- | --- | --- | --- | --- | --- | ---: | ---: |")
    for record in report["failures"]:
        signals = ", ".join(record.get("signals") or []) or "-"
        subcategory = record.get("verifier_subcategory")
        if subcategory:
            detail = record.get("verifier_detail") or ""
            sub_text = f"`{subcategory}`" + (f"：{detail}" if detail else "")
        else:
            sub_text = "-"
        tokens = f"{record['input_tokens']:,}/{record['output_tokens']:,}"
        duration = record.get("duration_sec")
        duration_text = f"{duration:.0f}" if isinstance(duration, (int, float)) else "-"
        lines.append(
            f"| `{record['task']}` | `{record['category']}` | {_md_escape(sub_text)} | "
            f"{_md_escape(signals)} | "
            f"{_md_escape(record.get('reason') or '')} | {tokens} | "
            f"${record['cost_usd']:.4f} | {duration_text} |"
        )
    judged = [r for r in report["failures"] if isinstance(r.get("llm_judge"), dict)]
    if judged:
        lines.append("")
        lines.append("## LLM 裁判结论")
        lines.append("")
        lines.append("| 任务 | 规则分类 | 裁判分类 | 根因 | 建议修复 | 置信度 |")
        lines.append("| --- | --- | --- | --- | --- | ---: |")
        for record in judged:
            verdict = record["llm_judge"]
            if verdict.get("ok") is False:
                lines.append(
                    f"| `{record['task']}` | `{record['category']}` | 失败 | "
                    f"{_md_escape(verdict.get('error') or 'judge error')} | - | - |"
                )
                continue
            confidence = verdict.get("confidence")
            conf_text = (
                f"{float(confidence):.2f}"
                if isinstance(confidence, (int, float)) and not isinstance(confidence, bool)
                else "-"
            )
            lines.append(
                f"| `{record['task']}` | `{record['category']}` | "
                f"`{verdict.get('category', 'other')}` | "
                f"{_md_escape(verdict.get('root_cause') or '')} | "
                f"{_md_escape(verdict.get('suggested_fix') or '')} | {conf_text} |"
            )
    if report["failures"]:
        lines.append("")
        lines.append("> 分类由 `scripts/classify_harbor_failures.py` 根据 trial 的 `result.json`、"
                     "`exception.txt`、`verifier/test-stdout.txt`、`agent/forge.log` 与 "
                     "`agent/forge-usage.json` 自动判定；可用 `--llm-judge` 追加模型二次归因。")
    lines.append("")
    return "\n".join(lines)


# ---------------------------------------------------------------------------
# Optional LLM judge hook
# ---------------------------------------------------------------------------

JudgeFn = Callable[[dict[str, Any]], dict[str, Any]]

_JUDGE_SYSTEM_PROMPT = (
    "You are triaging failed Terminal-Bench/Harbor agent trials. "
    "Classify the root cause into one of: max_turns_exceeded, stream_interrupted, "
    "runtime_timeout, verifier_timeout, infra_verifier_error, verifier_failed, "
    "environment_error, other. "
    "Reply with a single JSON object: "
    '{"category": "...", "root_cause": "...", "suggested_fix": "...", "confidence": 0.0-1.0}.'
)


def build_judge_prompt(record: dict[str, Any]) -> str:
    payload = {
        "task": record.get("task"),
        "category_rule_based": record.get("category"),
        "verifier_subcategory": record.get("verifier_subcategory"),
        "verifier_detail": record.get("verifier_detail"),
        "signals": record.get("signals"),
        "reward": record.get("reward"),
        "exception_type": record.get("exception_type"),
        "exception_message": record.get("exception_message"),
        "usage_error": record.get("usage_error"),
        "log_error_lines": record.get("log_error_lines"),
        "log_excerpt": record.get("log_excerpt"),
        "verifier_stdout_tail": record.get("verifier_stdout_tail"),
        "trajectory": record.get("trajectory"),
        "tool_calls_logged": record.get("tool_calls_logged"),
        "verifier_infra": record.get("verifier_infra"),
    }
    return json.dumps(payload, ensure_ascii=False, indent=2)


def parse_judge_response(content: str) -> dict[str, Any]:
    text = (content or "").strip()
    if text.startswith("```"):
        text = re.sub(r"^```[a-zA-Z]*\s*|\s*```$", "", text)
    try:
        data = json.loads(text)
    except json.JSONDecodeError:
        match = re.search(r"\{.*\}", text, re.DOTALL)
        if not match:
            raise ValueError(f"judge response is not JSON: {content[:200]!r}")
        data = json.loads(match.group(0))
    if not isinstance(data, dict):
        raise ValueError("judge response must be a JSON object")
    category = str(data.get("category") or "other").strip()
    if category not in CATEGORIES:
        category = "other"
    confidence = _coerce_float(data.get("confidence"))
    return {
        "category": category,
        "root_cause": str(data.get("root_cause") or "")[:MAX_EXCERPT_CHARS],
        "suggested_fix": str(data.get("suggested_fix") or "")[:MAX_EXCERPT_CHARS],
        "confidence": confidence,
    }


def make_openai_judge(
    *,
    model: str,
    base_url: str = "https://api.openai.com/v1",
    api_key: str = "",
    timeout: float = 60.0,
) -> JudgeFn:
    """Build a judge callable that queries an OpenAI-compatible chat endpoint."""

    def judge(record: dict[str, Any]) -> dict[str, Any]:
        url = base_url.rstrip("/") + "/chat/completions"
        body = {
            "model": model,
            "temperature": 0,
            "messages": [
                {"role": "system", "content": _JUDGE_SYSTEM_PROMPT},
                {"role": "user", "content": build_judge_prompt(record)},
            ],
        }
        request = urllib.request.Request(
            url,
            data=json.dumps(body).encode("utf-8"),
            headers={
                "Content-Type": "application/json",
                "Authorization": f"Bearer {api_key}",
            },
            method="POST",
        )
        with urllib.request.urlopen(request, timeout=timeout) as resp:
            payload = json.loads(resp.read().decode("utf-8"))
        content = payload["choices"][0]["message"]["content"]
        result = parse_judge_response(content)
        result["model"] = model
        return result

    return judge


def judge_failure(
    record: dict[str, Any], judge_fn: JudgeFn | None = None
) -> dict[str, Any] | None:
    """Run an optional judge callable on one failed record.

    ``judge_fn`` receives the classified record and returns a dict (see
    ``parse_judge_response`` for the expected shape). Errors are captured in the
    returned dict instead of propagating so a batch report never aborts.
    """
    if judge_fn is None:
        return None
    try:
        raw = judge_fn(record)
        if isinstance(raw, str):
            result = parse_judge_response(raw)
        elif isinstance(raw, dict):
            result = dict(raw)
            if "category" in result and result["category"] not in CATEGORIES:
                result["category"] = "other"
        else:
            raise TypeError("judge_fn must return dict or str")
        result.setdefault("ok", True)
        return result
    except Exception as exc:  # judge failures must not abort the report
        return {"ok": False, "error": f"{type(exc).__name__}: {exc}"}


def apply_llm_judge(
    report: dict[str, Any], judge_fn: JudgeFn | None
) -> dict[str, Any]:
    if judge_fn is None:
        return report
    for record in report.get("failures", []):
        verdict = judge_failure(record, judge_fn)
        if verdict is not None:
            record["llm_judge"] = verdict
    return report


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument(
        "--jobs-dir",
        nargs="+",
        default=["jobs"],
        help="Harbor jobs directory (parent of job dirs) or individual job dir(s).",
    )
    parser.add_argument("--json-out", default="", help="Write JSON report to this path.")
    parser.add_argument("--md-out", default="", help="Write Markdown report to this path.")
    parser.add_argument(
        "--latest",
        action="store_true",
        help="Only analyze the newest job directory under each --jobs-dir.",
    )
    parser.add_argument(
        "--llm-judge",
        action="store_true",
        help="Send failed trials to an OpenAI-compatible model for root-cause triage.",
    )
    parser.add_argument("--judge-model", default=os.environ.get("FORGE_JUDGE_MODEL", "gpt-4o-mini"))
    parser.add_argument(
        "--judge-base-url",
        default=os.environ.get("FORGE_JUDGE_BASE_URL", "https://api.openai.com/v1"),
    )
    parser.add_argument(
        "--judge-api-key-env",
        default="OPENAI_API_KEY",
        help="Environment variable holding the judge API key.",
    )
    args = parser.parse_args(argv)

    targets: list[Path] = []
    for raw in args.jobs_dir:
        jobs = find_job_dirs(raw)
        if args.latest and jobs:
            jobs = [jobs[-1]]
        if not jobs:
            print(f"warning: no Harbor jobs found under {raw}", file=sys.stderr)
        targets.extend(jobs)

    records, job_paths = collect_records(targets)
    incomplete_dirs: list[str] = []
    for job_dir in targets:
        incomplete_dirs.extend(str(d) for d in find_incomplete_trial_dirs(job_dir))
    report = summarize(records, job_paths, incomplete_dirs=incomplete_dirs)

    judge_fn: JudgeFn | None = None
    if args.llm_judge:
        api_key = os.environ.get(args.judge_api_key_env, "")
        if not api_key:
            print(
                f"warning: --llm-judge skipped: {args.judge_api_key_env} is not set",
                file=sys.stderr,
            )
        else:
            judge_fn = make_openai_judge(
                model=args.judge_model,
                base_url=args.judge_base_url,
                api_key=api_key,
            )
            report = apply_llm_judge(report, judge_fn)
            report["llm_judge"] = {"model": args.judge_model, "base_url": args.judge_base_url}

    if args.json_out:
        out = Path(args.json_out)
        out.parent.mkdir(parents=True, exist_ok=True)
        out.write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")

    markdown = render_markdown(report)
    if args.md_out:
        out = Path(args.md_out)
        out.parent.mkdir(parents=True, exist_ok=True)
        out.write_text(markdown, encoding="utf-8")
    if not args.json_out and not args.md_out:
        try:
            sys.stdout.reconfigure(encoding="utf-8", errors="replace")
        except (AttributeError, ValueError):
            pass
        print(markdown)
    else:
        t = report["totals"]
        print(
            f"classified {t['trials']} trials: passed={t['passed']} failed={t['failed']} "
            f"pass@1={t['pass_at_1']}% cost=${t['cost_usd']:.4f}"
        )
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
