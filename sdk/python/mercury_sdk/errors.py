from __future__ import annotations

import email.utils
import json
import time
from typing import Any, Dict, Mapping, Optional


class MercuryError(Exception):
    """Every failure the client reports.

    ``status`` is the HTTP status, or 0 when no response was received
    (``code`` is then "network_error" or "stream_interrupted") or when a
    stream reported an ``error`` event.
    """

    def __init__(
        self,
        status: int,
        code: str,
        message: str,
        *,
        field: Optional[str] = None,
        reason: Optional[str] = None,
        retry_after: Optional[int] = None,
        body: Optional[Dict[str, Any]] = None,
    ) -> None:
        super().__init__(message)
        self.status = status
        self.code = code
        self.message = message
        #: For "validation" errors: the request field at fault, e.g. "user".
        self.field = field
        #: For "validation" errors: why, e.g. "required".
        self.reason = reason
        #: Seconds from the Retry-After header (429 and 503 answers).
        self.retry_after = retry_after
        #: The whole error object the server sent, if any.
        self.body = body

    def __str__(self) -> str:
        where = f" (field {self.field})" if self.field else ""
        status = f"{self.status} " if self.status else ""
        return f"{status}{self.code}: {self.message}{where}"

    def __repr__(self) -> str:
        return f"MercuryError(status={self.status!r}, code={self.code!r}, message={self.message!r})"


def parse_retry_after(value: Optional[str]) -> Optional[int]:
    if not value or not value.strip():
        return None
    v = value.strip()
    if v.isdigit():
        return int(v)
    try:
        t = email.utils.parsedate_to_datetime(v)
    except (TypeError, ValueError):
        return None
    if t is None:
        return None
    return max(0, int(t.timestamp() - time.time() + 0.999))


def error_from_response(status: int, reason: str, headers: Mapping[str, str], raw: bytes) -> MercuryError:
    retry_after = parse_retry_after(headers.get("Retry-After"))
    text = raw.decode("utf-8", errors="replace")
    body: Optional[Dict[str, Any]] = None
    try:
        parsed = json.loads(text)
        err = parsed.get("error") if isinstance(parsed, dict) else None
        if isinstance(err, dict) and isinstance(err.get("code"), str):
            body = err
    except ValueError:
        pass
    if body is not None:
        return MercuryError(
            status,
            body["code"],
            str(body.get("message", "")),
            field=body.get("field") or None,
            reason=body.get("reason") or None,
            retry_after=retry_after,
            body=body,
        )
    message = text.strip()[:200] or f"HTTP {status} {reason}".strip()
    return MercuryError(status, f"http_{status}", message, retry_after=retry_after)
