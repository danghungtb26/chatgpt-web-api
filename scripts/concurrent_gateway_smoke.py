#!/usr/bin/env python3
"""Sanitized concurrent smoke/load test for the local gptweb2api gateway."""

from __future__ import annotations

import argparse
import hashlib
import json
import math
import re
import secrets
import socket
import sys
import threading
import time
from collections import Counter
from concurrent.futures import ThreadPoolExecutor
from dataclasses import dataclass
from pathlib import Path
from typing import Any, BinaryIO, Callable
from urllib.error import HTTPError, URLError
from urllib.request import (
    HTTPRedirectHandler,
    ProxyHandler,
    Request,
    build_opener,
)


CHAT_GATEWAY_URL = "http://127.0.0.1:8788/v1/chat/completions"
RESPONSES_GATEWAY_URL = "http://127.0.0.1:8788/v1/responses"
API_KEY_NAME = "GPTWEB_API_KEY"
MAX_ENV_BYTES = 1024 * 1024
MAX_RESPONSE_BYTES = 1024 * 1024
MAX_CONCURRENCY = 256
MAX_FAILURE_GROUPS = 20
MAX_ERROR_TYPE_CHARS = 80
MAX_ERROR_CODE_CHARS = 80
MAX_ERROR_MESSAGE_CHARS = 240


class ConfigurationError(Exception):
    """A configuration failure with a pre-sanitized public description."""

    def __init__(self, code: str, public_message: str) -> None:
        super().__init__(public_message)
        self.code = code
        self.public_message = public_message


class NoRedirectHandler(HTTPRedirectHandler):
    """Keep the Authorization header on the fixed loopback origin."""

    def redirect_request(  # type: ignore[override]
        self,
        req: Request,
        fp: BinaryIO,
        code: int,
        msg: str,
        headers: Any,
        newurl: str,
    ) -> None:
        return None


@dataclass(frozen=True)
class SafeError:
    error_type: str
    code: str | None
    message: str


@dataclass(frozen=True)
class RequestResult:
    status: int | None
    latency_ms: float
    http_success: bool
    exact_match: bool
    error: SafeError | None
    first_event_ms: float | None = None
    text_chunk_count: int = 0


class InFlightTracker:
    def __init__(self) -> None:
        self._lock = threading.Lock()
        self._current = 0
        self._maximum = 0

    def enter(self) -> None:
        with self._lock:
            self._current += 1
            self._maximum = max(self._maximum, self._current)

    def leave(self) -> None:
        with self._lock:
            self._current -= 1

    @property
    def maximum(self) -> int:
        with self._lock:
            return self._maximum


class ResultAccumulator:
    def __init__(self) -> None:
        self._lock = threading.Lock()
        self.completed = 0
        self.http_successes = 0
        self.exact_matches = 0
        self.status_counts: Counter[str] = Counter()
        self.failure_counts: Counter[tuple[str, str, str | None, str]] = Counter()
        self.latencies_ms: list[float] = []
        self.first_event_latencies_ms: list[float] = []
        self.text_chunk_counts: list[int] = []

    def add(self, result: RequestResult) -> None:
        status_key = str(result.status) if result.status is not None else "transport_error"
        with self._lock:
            self.completed += 1
            self.http_successes += int(result.http_success)
            self.exact_matches += int(result.exact_match)
            self.status_counts[status_key] += 1
            self.latencies_ms.append(result.latency_ms)
            if result.first_event_ms is not None:
                self.first_event_latencies_ms.append(result.first_event_ms)
                self.text_chunk_counts.append(result.text_chunk_count)
            if result.error is not None:
                key = (
                    status_key,
                    result.error.error_type,
                    result.error.code,
                    result.error.message,
                )
                self.failure_counts[key] += 1

    def add_missing(self, count: int) -> None:
        if count <= 0:
            return
        error = SafeError(
            "client_internal_error",
            "worker_failed",
            "One or more local test workers stopped before issuing their requests.",
        )
        with self._lock:
            self.status_counts["client_error"] += count
            self.failure_counts[
                ("client_error", error.error_type, error.code, error.message)
            ] += count


def _strip_unquoted_comment(value: str) -> str:
    for index, char in enumerate(value):
        if char == "#" and (index == 0 or value[index - 1].isspace()):
            return value[:index].rstrip()
    return value.strip()


def _parse_quoted_value(value: str) -> str:
    quote = value[0]
    output: list[str] = []
    index = 1
    escapes = {"n": "\n", "r": "\r", "t": "\t", '"': '"', "\\": "\\"}

    while index < len(value):
        char = value[index]
        if char == quote:
            tail = value[index + 1 :].strip()
            if tail and not tail.startswith("#"):
                raise ConfigurationError(
                    "invalid_dotenv_value",
                    "The repository .env contains an invalid GPTWEB_API_KEY assignment.",
                )
            return "".join(output)
        if quote == '"' and char == "\\" and index + 1 < len(value):
            following = value[index + 1]
            if following in escapes:
                output.append(escapes[following])
                index += 2
                continue
        output.append(char)
        index += 1

    raise ConfigurationError(
        "invalid_dotenv_value",
        "The repository .env contains an invalid GPTWEB_API_KEY assignment.",
    )


def parse_dotenv_api_key(text: str) -> str:
    """Parse only GPTWEB_API_KEY, without evaluating or exposing other values."""

    found: str | None = None
    for raw_line in text.splitlines():
        line = raw_line.lstrip("\ufeff \t")
        if not line or line.startswith("#"):
            continue
        if line.startswith("export") and len(line) > 6 and line[6].isspace():
            line = line[7:].lstrip()
        if "=" not in line:
            continue
        name, raw_value = line.split("=", 1)
        if name.strip() != API_KEY_NAME:
            continue

        value = raw_value.strip()
        if value.startswith(("'", '"')):
            found = _parse_quoted_value(value)
        else:
            found = _strip_unquoted_comment(value)

    if found is None or not found:
        raise ConfigurationError(
            "missing_api_key",
            "The repository .env does not contain a non-empty GPTWEB_API_KEY.",
        )
    if len(found) > 8192 or any(char in found for char in "\r\n\x00"):
        raise ConfigurationError(
            "invalid_api_key",
            "The repository GPTWEB_API_KEY is not safe to use as an HTTP header.",
        )
    return found


def load_repo_api_key() -> str:
    env_path = Path(__file__).resolve().parent.parent / ".env"
    try:
        if env_path.stat().st_size > MAX_ENV_BYTES:
            raise ConfigurationError(
                "dotenv_too_large",
                "The repository .env is too large to read safely.",
            )
        text = env_path.read_text(encoding="utf-8-sig")
    except ConfigurationError:
        raise
    except (OSError, UnicodeError) as exc:
        raise ConfigurationError(
            "dotenv_unreadable",
            "The repository .env could not be read.",
        ) from exc
    return parse_dotenv_api_key(text)


_CREDENTIAL_VALUE_RE = re.compile(
    r"(?i)\b(authorization|proxy-authorization|cookie|set-cookie|"
    r"access[_-]?token|refresh[_-]?token|id[_-]?token|api[_-]?key|"
    r"session(?:[_-]?token)?|conduit[_-]?token|sentinel(?:[_-]?[a-z]+)?|"
    r"proof(?:[_-]?[a-z]+)?|turnstile(?:[_-]?[a-z]+)?|oauth|csrf(?:[_-]?token)?|"
    r"account[_-]?id|user[_-]?id|organization[_-]?id|project[_-]?id)\b"
    r"(\s*[:=]\s*)(?:\"[^\"]*\"|'[^']*'|[^\s,;]+)"
)
_SENSITIVE_HEADER_RE = re.compile(
    r"(?im)\b(authorization|proxy-authorization|cookie|set-cookie)\s*:\s*[^\r\n]*"
)
_BEARER_RE = re.compile(r"(?i)\bBearer\s+[^\s,;]+")
_OAUTH_RE = re.compile(r"(?i)\bOAuth\s+[^\s,;]+")
_URL_RE = re.compile(r"(?i)https?://[^\s<>]+")
_EMAIL_RE = re.compile(r"(?i)\b[A-Z0-9._%+-]+@[A-Z0-9.-]+\.[A-Z]{2,}\b")
_UUID_RE = re.compile(
    r"(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[1-5][0-9a-f]{3}-"
    r"[89ab][0-9a-f]{3}-[0-9a-f]{12}\b"
)
_JWT_RE = re.compile(r"\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}(?:\.[A-Za-z0-9_-]+)?\b")
_OPAQUE_RE = re.compile(r"(?<![A-Za-z0-9_+/=.-])[A-Za-z0-9_+/=.-]{48,}(?![A-Za-z0-9_+/=.-])")
_IDENTIFIER_RE = re.compile(
    r"(?i)\b(?:req|request|acct|account|user|org|organization|project|proj|conv|conversation)"
    r"[-_][A-Za-z0-9_-]{8,}\b"
)
_WINDOWS_USER_PATH_RE = re.compile(r"(?i)\b[A-Z]:\\Users\\[^\s<>]+")
_UNIX_USER_PATH_RE = re.compile(r"(?<!\w)(?:/home/|/mnt/[a-z]/)[^\s<>]+")


def sanitize_text(text: Any, known_secrets: tuple[str, ...], limit: int) -> str:
    if text is None:
        value = ""
    elif isinstance(text, (str, int, float, bool)):
        value = str(text)
    else:
        value = ""

    for secret in known_secrets:
        if secret:
            value = value.replace(secret, "[REDACTED]")
    value = _SENSITIVE_HEADER_RE.sub(
        lambda match: f"{match.group(1)}: [REDACTED]", value
    )
    value = _BEARER_RE.sub("Bearer [REDACTED]", value)
    value = _OAUTH_RE.sub("OAuth [REDACTED]", value)
    value = _CREDENTIAL_VALUE_RE.sub(
        lambda match: f"{match.group(1)}{match.group(2)}[REDACTED]", value
    )
    value = _URL_RE.sub("[REDACTED_URL]", value)
    value = _EMAIL_RE.sub("[REDACTED_EMAIL]", value)
    value = _UUID_RE.sub("[REDACTED_ID]", value)
    value = _JWT_RE.sub("[REDACTED_TOKEN]", value)
    value = _OPAQUE_RE.sub("[REDACTED_OPAQUE]", value)
    value = _IDENTIFIER_RE.sub("[REDACTED_ID]", value)
    value = _WINDOWS_USER_PATH_RE.sub("[REDACTED_PATH]", value)
    value = _UNIX_USER_PATH_RE.sub("[REDACTED_PATH]", value)
    value = " ".join(value.split())
    if len(value) > limit:
        value = value[: max(0, limit - 3)] + "..."
    return value


def _first_scalar(mapping: dict[str, Any], names: tuple[str, ...]) -> Any:
    for name in names:
        value = mapping.get(name)
        if isinstance(value, (str, int, float, bool)) and value != "":
            return value
    return None


def safe_error_from_body(
    body: bytes,
    status: int,
    known_secrets: tuple[str, ...],
    oversized: bool = False,
) -> SafeError:
    default_code = f"http_{status}"
    if oversized:
        return SafeError(
            "response_too_large",
            default_code,
            "The gateway error response exceeded the local safety limit.",
        )
    if not body:
        return SafeError("http_error", default_code, f"Gateway returned HTTP {status}.")

    try:
        payload = json.loads(body)
    except (UnicodeError, json.JSONDecodeError, ValueError):
        return SafeError(
            "http_error",
            default_code,
            f"Gateway returned HTTP {status} with a non-JSON error response.",
        )

    error_object: dict[str, Any] = {}
    if isinstance(payload, dict):
        nested = payload.get("error")
        if isinstance(nested, dict):
            error_object = nested
        elif isinstance(nested, str):
            error_object = {"message": nested}
        else:
            error_object = payload

    error_type = _first_scalar(error_object, ("type", "error_type")) or "http_error"
    code = _first_scalar(error_object, ("code", "error_code")) or default_code
    message = _first_scalar(error_object, ("message", "detail")) or f"Gateway returned HTTP {status}."

    return SafeError(
        sanitize_text(error_type, known_secrets, MAX_ERROR_TYPE_CHARS) or "http_error",
        sanitize_text(code, known_secrets, MAX_ERROR_CODE_CHARS) or None,
        sanitize_text(message, known_secrets, MAX_ERROR_MESSAGE_CHARS)
        or f"Gateway returned HTTP {status}.",
    )


def parse_chat_response(
    body: bytes,
    expected_token: str,
    known_secrets: tuple[str, ...],
    oversized: bool = False,
) -> tuple[bool, SafeError | None]:
    if oversized:
        return False, SafeError(
            "invalid_success_response",
            "response_too_large",
            "The gateway success response exceeded the local safety limit.",
        )
    try:
        payload = json.loads(body)
    except (UnicodeError, json.JSONDecodeError, ValueError):
        return False, SafeError(
            "invalid_success_response",
            "invalid_json",
            "The gateway success response was not valid JSON.",
        )
    if not isinstance(payload, dict):
        return False, SafeError(
            "invalid_success_response",
            "invalid_shape",
            "The gateway success response was not a JSON object.",
        )
    if "error" in payload:
        return False, safe_error_from_body(body, 200, known_secrets)

    choices = payload.get("choices")
    if not isinstance(choices, list) or not choices or not isinstance(choices[0], dict):
        return False, SafeError(
            "invalid_success_response",
            "missing_choice",
            "The gateway success response did not contain a usable first choice.",
        )
    message = choices[0].get("message")
    if not isinstance(message, dict) or not isinstance(message.get("content"), str):
        return False, SafeError(
            "invalid_success_response",
            "missing_content",
            "The gateway success response did not contain assistant text.",
        )
    if message["content"] != expected_token:
        return False, SafeError(
            "exact_match_error",
            "exact_mismatch",
            "The assistant response did not exactly match its per-request token.",
        )
    return True, None


def parse_responses_stream(
    body: bytes,
    expected_token: str,
    known_secrets: tuple[str, ...],
    oversized: bool = False,
) -> tuple[bool, SafeError | None]:
    if oversized:
        return False, SafeError(
            "invalid_success_response",
            "response_too_large",
            "The gateway Responses stream exceeded the local safety limit.",
        )
    try:
        lines = body.decode("utf-8").splitlines()
    except UnicodeError:
        return False, SafeError(
            "invalid_success_response",
            "invalid_utf8",
            "The gateway Responses stream was not valid UTF-8.",
        )

    deltas: list[str] = []
    completed = False
    for line in lines:
        if not line.startswith("data:"):
            continue
        data = line[5:].strip()
        if not data or data == "[DONE]":
            continue
        try:
            event = json.loads(data)
        except (json.JSONDecodeError, ValueError):
            return False, SafeError(
                "invalid_success_response",
                "invalid_sse_json",
                "The gateway Responses stream contained invalid JSON.",
            )
        if not isinstance(event, dict):
            continue
        event_type = event.get("type")
        if event_type == "response.output_text.delta" and isinstance(event.get("delta"), str):
            deltas.append(event["delta"])
        elif event_type == "response.completed":
            completed = True
        elif event_type == "error":
            encoded = json.dumps({"error": event}, separators=(",", ":")).encode()
            return False, safe_error_from_body(encoded, 200, known_secrets)

    if not completed:
        return False, SafeError(
            "invalid_success_response",
            "missing_completed_event",
            "The gateway Responses stream did not complete.",
        )
    if "".join(deltas) != expected_token:
        return False, SafeError(
            "exact_match_error",
            "exact_mismatch",
            "The Responses stream did not exactly match its per-request token.",
        )
    return True, None


def parse_chat_stream(
    body: bytes,
    expected_token: str,
    known_secrets: tuple[str, ...],
    oversized: bool = False,
) -> tuple[bool, SafeError | None]:
    if oversized:
        return False, SafeError(
            "invalid_success_response",
            "response_too_large",
            "The gateway Chat Completions stream exceeded the local safety limit.",
        )
    try:
        lines = body.decode("utf-8").splitlines()
    except UnicodeError:
        return False, SafeError(
            "invalid_success_response", "invalid_utf8", "The gateway Chat Completions stream was not valid UTF-8."
        )
    deltas: list[str] = []
    done = False
    for line in lines:
        if not line.startswith("data:"):
            continue
        data = line[5:].strip()
        if not data:
            continue
        if data == "[DONE]":
            done = True
            continue
        try:
            event = json.loads(data)
        except (json.JSONDecodeError, ValueError):
            return False, SafeError(
                "invalid_success_response", "invalid_sse_json", "The gateway Chat Completions stream contained invalid JSON."
            )
        if not isinstance(event, dict):
            continue
        if "error" in event:
            return False, safe_error_from_body(json.dumps(event, separators=(",", ":")).encode(), 200, known_secrets)
        choices = event.get("choices")
        if not isinstance(choices, list) or not choices or not isinstance(choices[0], dict):
            continue
        delta = choices[0].get("delta")
        if isinstance(delta, dict) and isinstance(delta.get("content"), str):
            deltas.append(delta["content"])
    if not done:
        return False, SafeError(
            "invalid_success_response", "missing_done_event", "The gateway Chat Completions stream did not complete."
        )
    if "".join(deltas) != expected_token:
        actual = "".join(deltas)
        common = 0
        for expected_char, actual_char in zip(expected_token, actual):
            if expected_char != actual_char:
                break
            common += 1
        return False, SafeError(
            "exact_match_error",
            "exact_mismatch",
            f"The Chat Completions stream differed after {common} characters (expected {len(expected_token)}, received {len(actual)}).",
        )
    return True, None


def _read_limited(stream: BinaryIO) -> tuple[bytes, bool]:
    body = stream.read(MAX_RESPONSE_BYTES + 1)
    return body[:MAX_RESPONSE_BYTES], len(body) > MAX_RESPONSE_BYTES


def count_stream_text_chunks(body: bytes, mode: str) -> int:
    count = 0
    try:
        lines = body.decode("utf-8").splitlines()
    except UnicodeError:
        return 0
    for line in lines:
        if not line.startswith("data:"):
            continue
        data = line[5:].strip()
        if not data or data == "[DONE]":
            continue
        try:
            event = json.loads(data)
        except (json.JSONDecodeError, ValueError):
            continue
        if not isinstance(event, dict):
            continue
        if mode == "responses-stream":
            if event.get("type") == "response.output_text.delta" and event.get("delta"):
                count += 1
            continue
        choices = event.get("choices")
        if isinstance(choices, list) and choices and isinstance(choices[0], dict):
            delta = choices[0].get("delta")
            if isinstance(delta, dict) and delta.get("content"):
                count += 1
    return count


def _transport_error(exc: Exception, known_secrets: tuple[str, ...]) -> SafeError:
    reason: Any = exc.reason if isinstance(exc, URLError) else exc
    if isinstance(reason, (TimeoutError, socket.timeout)):
        return SafeError("transport_error", "timeout", "The local gateway request timed out.")
    if isinstance(reason, ConnectionRefusedError):
        return SafeError(
            "transport_error",
            "connection_refused",
            "The local gateway refused the connection.",
        )
    reason_name = sanitize_text(type(reason).__name__, known_secrets, 60) or "network_error"
    return SafeError(
        "transport_error",
        "network_error",
        f"The local gateway request failed ({reason_name}).",
    )


def perform_request(
    index: int,
    run_nonce: str,
    api_key: str,
    timeout_seconds: float,
    tracker: InFlightTracker,
    open_request: Callable[..., Any],
    mode: str = "chat",
) -> RequestResult:
    expected_token = f"GW_SMOKE_{run_nonce}_{index:08d}"
    if mode.endswith("-stream"):
        suffix = hashlib.sha512(f"{run_nonce}:{index}:{mode}".encode("ascii")).hexdigest()
        expected_token += "_" + suffix
    known_secrets = (api_key, expected_token)
    if mode == "responses-stream":
        target_url = RESPONSES_GATEWAY_URL
        document: dict[str, Any] = {
            "model": "auto",
            "input": f"Reply with exactly this token and nothing else: {expected_token}",
            "stream": True,
            "store": False,
        }
    else:
        target_url = CHAT_GATEWAY_URL
        document = {
            "model": "auto",
            "messages": [
                {
                    "role": "developer",
                    "content": "Return only the exact token supplied by the user. Add no whitespace or punctuation.",
                },
                {"role": "user", "content": expected_token},
            ],
            "stream": mode == "chat-stream",
        }
    payload = json.dumps(document, separators=(",", ":")).encode("utf-8")
    request = Request(
        target_url,
        data=payload,
        headers={
            "Authorization": f"Bearer {api_key}",
            "Content-Type": "application/json",
            "Accept": "application/json",
            "User-Agent": "gptweb2api-concurrent-smoke/1",
        },
        method="POST",
    )

    status: int | None = None
    http_success = False
    exact_match = False
    error: SafeError | None = None
    first_event_ms: float | None = None
    text_chunk_count = 0
    started = time.perf_counter()
    tracker.enter()
    try:
        try:
            with open_request(request, timeout=timeout_seconds) as response:
                status = int(response.getcode())
                if mode.endswith("-stream"):
                    first_event_ms = (time.perf_counter() - started) * 1000.0
                body, oversized = _read_limited(response)
                if mode.endswith("-stream"):
                    text_chunk_count = count_stream_text_chunks(body, mode)
            http_success = 200 <= status < 300
            if http_success:
                parser = (
                    parse_responses_stream
                    if mode == "responses-stream"
                    else parse_chat_stream
                    if mode == "chat-stream"
                    else parse_chat_response
                )
                exact_match, error = parser(body, expected_token, known_secrets, oversized)
            else:
                error = safe_error_from_body(body, status, known_secrets, oversized)
        except HTTPError as exc:
            status = int(exc.code)
            try:
                body, oversized = _read_limited(exc)
                error = safe_error_from_body(body, status, known_secrets, oversized)
            except Exception:
                error = SafeError(
                    "response_read_error",
                    f"http_{status}",
                    "The gateway error response could not be read safely.",
                )
            finally:
                exc.close()
        except Exception as exc:
            error = _transport_error(exc, known_secrets)
    finally:
        tracker.leave()
        latency_ms = (time.perf_counter() - started) * 1000.0

    if error is None and not exact_match:
        error = SafeError(
            "client_internal_error",
            "missing_result",
            "The local test client did not obtain a valid result.",
        )
    return RequestResult(status, latency_ms, http_success, exact_match, error, first_event_ms, text_chunk_count)


def percentile(values: list[float], percent: float) -> float:
    """Nearest-rank percentile; stable and dependency-free."""

    if not values:
        return 0.0
    ordered = sorted(values)
    rank = max(1, math.ceil((percent / 100.0) * len(ordered)))
    return ordered[min(rank - 1, len(ordered) - 1)]


def _status_sort_key(item: tuple[str, int]) -> tuple[int, int | str]:
    status, _ = item
    if status.isdigit():
        return (0, int(status))
    return (1, status)


def build_summary(
    requested: int,
    concurrency: int,
    timeout_seconds: float,
    accumulator: ResultAccumulator,
    wall_time_seconds: float,
    max_in_flight: int,
    mode: str = "chat",
) -> dict[str, Any]:
    latencies = list(accumulator.latencies_ms)
    first_events = list(accumulator.first_event_latencies_ms)
    text_chunks = list(accumulator.text_chunk_counts)
    failures = sorted(
        accumulator.failure_counts.items(),
        key=lambda item: (-item[1], item[0][0], item[0][1], item[0][2] or "", item[0][3]),
    )
    shown_failures = failures[:MAX_FAILURE_GROUPS]
    omitted_failure_count = sum(count for _, count in failures[MAX_FAILURE_GROUPS:])

    failure_summary = []
    for (status, error_type, code, message), count in shown_failures:
        failure_summary.append(
            {
                "status": int(status) if status.isdigit() else status,
                "count": count,
                "error": {"type": error_type, "code": code, "message": message},
            }
        )

    rate_denominator = requested if requested > 0 else 1
    return {
        "mode": mode,
        "requests": requested,
        "completed": accumulator.completed,
        "concurrency": concurrency,
        "timeout_seconds": timeout_seconds,
        "status_counts": {
            status: count
            for status, count in sorted(accumulator.status_counts.items(), key=_status_sort_key)
        },
        "http_success": {
            "count": accumulator.http_successes,
            "rate_pct": round(100.0 * accumulator.http_successes / rate_denominator, 2),
        },
        "exact_match": {
            "count": accumulator.exact_matches,
            "rate_pct": round(100.0 * accumulator.exact_matches / rate_denominator, 2),
        },
        "latency_ms": {
            "sample_count": len(latencies),
            "p50": round(percentile(latencies, 50), 2),
            "p95": round(percentile(latencies, 95), 2),
            "max": round(max(latencies), 2) if latencies else 0.0,
        },
        "first_event_ms": {
            "sample_count": len(first_events),
            "p50": round(percentile(first_events, 50), 2),
            "p95": round(percentile(first_events, 95), 2),
            "max": round(max(first_events), 2) if first_events else 0.0,
        },
        "text_chunks": {
            "sample_count": len(text_chunks),
            "total": sum(text_chunks),
            "p50": round(percentile([float(value) for value in text_chunks], 50), 2),
            "max": max(text_chunks) if text_chunks else 0,
        },
        "wall_time_seconds": round(wall_time_seconds, 3),
        "max_in_flight": max_in_flight,
        "failure_summary": failure_summary,
        "omitted_failure_count": omitted_failure_count,
    }


def run_load_test(
    request_count: int,
    concurrency: int,
    timeout_seconds: float,
    api_key: str,
    mode: str = "chat",
) -> dict[str, Any]:
    accumulator = ResultAccumulator()
    tracker = InFlightTracker()
    run_nonce = secrets.token_hex(8)
    worker_count = min(request_count, concurrency)
    index_lock = threading.Lock()
    next_index = 0

    def claim_index() -> int | None:
        nonlocal next_index
        with index_lock:
            if next_index >= request_count:
                return None
            claimed = next_index
            next_index += 1
            return claimed

    def worker() -> None:
        # Explicitly disable proxies and redirects so credentials stay on loopback.
        opener = build_opener(ProxyHandler({}), NoRedirectHandler())
        while True:
            index = claim_index()
            if index is None:
                return
            result = perform_request(
                index,
                run_nonce,
                api_key,
                timeout_seconds,
                tracker,
                opener.open,
                mode,
            )
            accumulator.add(result)

    started = time.perf_counter()
    worker_failed = False
    with ThreadPoolExecutor(max_workers=worker_count, thread_name_prefix="gateway-smoke") as pool:
        futures = [pool.submit(worker) for _ in range(worker_count)]
        for future in futures:
            try:
                future.result()
            except Exception:
                worker_failed = True
    wall_time_seconds = time.perf_counter() - started

    if worker_failed or accumulator.completed < request_count:
        accumulator.add_missing(request_count - accumulator.completed)
    return build_summary(
        request_count,
        concurrency,
        timeout_seconds,
        accumulator,
        wall_time_seconds,
        tracker.maximum,
        mode,
    )


def _self_test_dotenv() -> None:
    text = "\ufeff# comment\nIGNORED=value\nexport GPTWEB_API_KEY='first'\nGPTWEB_API_KEY=final#part # comment\n"
    if parse_dotenv_api_key(text) != "final#part":
        raise AssertionError
    if parse_dotenv_api_key('GPTWEB_API_KEY="quoted#value"\n') != "quoted#value":
        raise AssertionError


def _self_test_error_sanitizing() -> None:
    secret = "unit-secret-that-must-never-appear"
    body = json.dumps(
        {
            "error": {
                "type": "upstream_error",
                "code": "forbidden",
                "message": (
                    f"Authorization: Bearer {secret}; user@example.com; "
                    "https://example.invalid/path?token=unsafe\n"
                    "account_id=acct_private123456; OAuth oauth-private"
                ),
            }
        }
    ).encode()
    error = safe_error_from_body(body, 503, (secret,))
    rendered = json.dumps(error.__dict__)
    if (
        secret in rendered
        or "user@example.com" in rendered
        or "token=unsafe" in rendered
        or "acct_private123456" in rendered
        or "oauth-private" in rendered
    ):
        raise AssertionError
    if error.error_type != "upstream_error" or error.code != "forbidden":
        raise AssertionError


def _self_test_chat_parsing() -> None:
    token = "GW_SMOKE_UNIT_1"
    body = json.dumps(
        {"choices": [{"message": {"role": "assistant", "content": token}}]}
    ).encode()
    exact, error = parse_chat_response(body, token, (token,))
    if not exact or error is not None:
        raise AssertionError
    exact, error = parse_chat_response(body, token + "_different", (token,))
    if exact or error is None or error.code != "exact_mismatch":
        raise AssertionError


def _self_test_responses_stream_parsing() -> None:
    token = "GW_SMOKE_UNIT_RESPONSE_1"
    body = (
        'event: response.output_text.delta\n'
        'data: {"type":"response.output_text.delta","delta":"GW_SMOKE_"}\n\n'
        'event: response.output_text.delta\n'
        'data: {"type":"response.output_text.delta","delta":"UNIT_RESPONSE_1"}\n\n'
        'event: response.completed\n'
        'data: {"type":"response.completed","response":{}}\n\n'
    ).encode()
    exact, error = parse_responses_stream(body, token, (token,))
    if not exact or error is not None:
        raise AssertionError


def _self_test_chat_stream_parsing() -> None:
    token = "GW_SMOKE_UNIT_CHAT_STREAM_1"
    body = (
        'data: {"choices":[{"delta":{"role":"assistant","content":"GW_SMOKE_UNIT_"}}]}\n\n'
        'data: {"choices":[{"delta":{"content":"CHAT_STREAM_1"}}]}\n\n'
        'data: {"choices":[{"delta":{},"finish_reason":"stop"}]}\n\n'
        'data: [DONE]\n\n'
    ).encode()
    exact, error = parse_chat_stream(body, token, (token,))
    if not exact or error is not None:
        raise AssertionError


def _self_test_statistics() -> None:
    accumulator = ResultAccumulator()
    accumulator.add(RequestResult(200, 10.0, True, True, None))
    accumulator.add(
        RequestResult(
            200,
            20.0,
            True,
            False,
            SafeError("exact_match_error", "exact_mismatch", "Mismatch."),
        )
    )
    accumulator.add(
        RequestResult(
            503,
            30.0,
            False,
            False,
            SafeError("upstream_error", "busy", "Busy."),
        )
    )
    accumulator.add(
        RequestResult(
            None,
            40.0,
            False,
            False,
            SafeError("transport_error", "timeout", "Timed out."),
        )
    )
    summary = build_summary(4, 2, 60.0, accumulator, 0.2, 2, "chat")
    if summary["status_counts"] != {"200": 2, "503": 1, "transport_error": 1}:
        raise AssertionError
    if summary["http_success"]["rate_pct"] != 50.0:
        raise AssertionError
    if summary["exact_match"]["rate_pct"] != 25.0:
        raise AssertionError
    if summary["latency_ms"] != {
        "sample_count": 4,
        "p50": 20.0,
        "p95": 40.0,
        "max": 40.0,
    }:
        raise AssertionError


def run_self_test() -> int:
    tests = (
        ("dotenv_parsing", _self_test_dotenv),
        ("error_sanitizing", _self_test_error_sanitizing),
        ("chat_parsing", _self_test_chat_parsing),
        ("responses_stream_parsing", _self_test_responses_stream_parsing),
        ("chat_stream_parsing", _self_test_chat_stream_parsing),
        ("statistics", _self_test_statistics),
    )
    failed: list[str] = []
    for name, test in tests:
        try:
            test()
        except Exception:
            failed.append(name)
    output: dict[str, Any] = {
        "self_test": {
            "status": "ok" if not failed else "failed",
            "tests": len(tests),
        }
    }
    if failed:
        output["self_test"]["failed"] = failed
    print(json.dumps(output, ensure_ascii=False, separators=(",", ":")))
    return 0 if not failed else 1


def positive_int(value: str) -> int:
    parsed = int(value)
    if parsed <= 0:
        raise argparse.ArgumentTypeError("must be greater than zero")
    return parsed


def positive_float(value: str) -> float:
    parsed = float(value)
    if not math.isfinite(parsed) or parsed <= 0:
        raise argparse.ArgumentTypeError("must be a finite number greater than zero")
    return parsed


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        description=(
            "Run sanitized concurrent exact-token requests against the local "
            "gptweb2api Chat Completions or Responses gateway."
        )
    )
    parser.add_argument(
        "--mode",
        choices=("chat", "chat-stream", "responses-stream"),
        default="chat",
        help="API shape to test (default: chat)",
    )
    parser.add_argument(
        "--requests",
        type=positive_int,
        default=20,
        help="total requests to issue (default: 20)",
    )
    parser.add_argument(
        "--concurrency",
        type=positive_int,
        default=4,
        help=f"maximum concurrent requests, up to {MAX_CONCURRENCY} (default: 4)",
    )
    parser.add_argument(
        "--timeout",
        type=positive_float,
        default=300.0,
        help="per-request network timeout in seconds (default: 300)",
    )
    parser.add_argument(
        "--self-test",
        action="store_true",
        help="run offline parser/sanitizer/statistics tests; do not read .env or use the network",
    )
    return parser


def print_public_error(error_type: str, code: str, message: str) -> None:
    print(
        json.dumps(
            {"error": {"type": error_type, "code": code, "message": message}},
            ensure_ascii=False,
            separators=(",", ":"),
        )
    )


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    if args.self_test:
        return run_self_test()
    if args.concurrency > MAX_CONCURRENCY:
        print_public_error(
            "invalid_argument",
            "concurrency_too_high",
            f"--concurrency must not exceed {MAX_CONCURRENCY}.",
        )
        return 2

    try:
        api_key = load_repo_api_key()
    except ConfigurationError as exc:
        print_public_error("configuration_error", exc.code, exc.public_message)
        return 2

    try:
        summary = run_load_test(args.requests, args.concurrency, args.timeout, api_key, args.mode)
    except KeyboardInterrupt:
        print_public_error("interrupted", "keyboard_interrupt", "The load test was interrupted.")
        return 130
    except Exception:
        print_public_error(
            "client_internal_error",
            "unexpected_failure",
            "The local test client failed without exposing diagnostic data.",
        )
        return 1

    print(json.dumps(summary, ensure_ascii=False, separators=(",", ":")))
    return 0 if summary["exact_match"]["count"] == args.requests else 1


if __name__ == "__main__":
    raise SystemExit(main())
